// Package slackio は、Slack とやり取りする唯一のパッケージ。
// Socket Mode でつなぎ、DM とメンションを bot.Message にして渡し（slackio.go）、
// bot.Poster として投稿、リアクション、作業中の印（post.go）と、回答のストリーミング（stream.go）をする。
package slackio

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"sync"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
	"golang.org/x/time/rate"

	"github.com/turquoise-mtis/slac/internal/bot"
)

// Conn は、Slack とのつながり。
type Conn struct {
	api     *slack.Client
	sm      *socketmode.Client
	teamID  string        // AuthTest が auth.test で取る。チャンネルでストリーミングするときに要る
	appends *rate.Limiter // chat.appendStream を呼ぶ間を、すべての回答のメッセージを合わせて空ける
}

// appendInterval は、chat.appendStream を呼ぶ間隔。上限（Tier 4。アプリとワークスペースごとに1分に100回ほど）は、
// 同時に動く回答のメッセージの書き足しを合わせて数えるので、Conn 全体でこの間隔を空ける（1分に86回ほど）。
const appendInterval = 700 * time.Millisecond

// New は、appToken（xapp-）で Socket Mode につなぎ、botToken（xoxb-）で Web API を呼ぶ Conn を返す。
func New(appToken, botToken string) *Conn {
	// slack-go の既定の http.Client には期限がない。投稿が止まると、そのスレッドの次の質問が始まらず、止めるときにも終われないので、期限を付ける。
	// 期限は、429 で待って送り直す分も含めた、1回の呼び出し全体にかかる。
	client := &http.Client{Timeout: 30 * time.Second, Transport: retryTransport{base: http.DefaultTransport}}
	api := slack.New(botToken, slack.OptionAppLevelToken(appToken), slack.OptionHTTPClient(client))
	return &Conn{api: api, sm: socketmode.New(api), appends: rate.NewLimiter(rate.Every(appendInterval), 1)}
}

// AuthTest は、Slack の auth.test を呼び、Bot 自身のユーザー ID を返す。トークンの誤りもここで分かる。
// あわせてワークスペースの ID を覚える（Run の前に呼ぶ）。
func (c *Conn) AuthTest(ctx context.Context) (botUserID string, err error) {
	auth, err := c.api.AuthTestContext(ctx)
	if err != nil {
		return "", err
	}
	c.teamID = auth.TeamID
	return auth.UserID, nil
}

// Run は、Socket Mode でつなぎ、届いた DM とメンションを、届いた順に1件ずつ handle に渡す。
// handle が戻るまで次のイベントを読まないので、handle は待たずに戻ること。
// 切れても自分で張り直し、ctx が切れるか、トークンが無効などでやり直しても無駄なときだけ戻る（nil は返さない）。
// 戻った後は handle を呼ばない（呼び出し側が、受け付けた質問の片付けを待てるように）。
func (c *Conn) Run(ctx context.Context, handle func(context.Context, bot.Message)) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { c.receive(ctx, handle) })
	err := c.sm.RunContext(ctx)
	cancel() // RunContext が自分から戻ったときも、receive を止める
	wg.Wait()
	return err
}

// receive は、ctx が切れるまで Socket Mode のイベントを読み、DM とメンションを1件ずつ handle に渡す。
func (c *Conn) receive(ctx context.Context, handle func(context.Context, bot.Message)) {
	// seen は、受け取った投稿の channel と ts。Slack が同じイベントを再送しても、二度答えないため。
	// このループの中だけで使うので、ロックは要らない。
	seen := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case evt := <-c.sm.Events:
			// トークンの種類の誤り（xapp- の欄に xoxb- など）は、slack-go が張り直しを黙って続けるので、ここでログに出す。
			if ce, ok := evt.Data.(*slack.ConnectionErrorEvent); ok {
				slog.Warn("Slack につなげませんでした。待ってからつなぎ直します", "attempt", ce.Attempt, "backoff", ce.Backoff, "err", ce.ErrorObj)
				continue
			}
			ev, ok := evt.Data.(slackevents.EventsAPIEvent)
			if !ok {
				// hello や切断などは slack-go が扱う。Data がこの型になるのは events_api のときだけ。
				continue
			}
			if err := c.sm.Ack(*evt.Request); err != nil {
				slog.Warn("ack を送れませんでした", "err", err)
			}
			m, ok := toMessage(ev.InnerEvent.Data)
			if key := m.Channel + "/" + m.TS; ok && !seen[key] {
				seen[key] = true
				handle(ctx, m) // goroutine にしない。同じスレッドの質問を、送った順に答えるため
			}
		}
	}
}

// retryTransport は、Slack が 429（Too Many Requests）を返したら、Retry-After の秒数だけ待って、同じ要求を1回だけ送り直す。
// 429 は Slack が受け付けずに断ったものなので、投稿を送り直しても2つにはならない。
// 待つと要求の期限（http.Client の Timeout）を過ぎるとき、送り直しても 429 のときは、429 をそのまま返す（slack-go が RateLimitedError にする）。
type retryTransport struct {
	base http.RoundTripper
}

// RoundTrip は、req を送り、429 なら待って1回だけ送り直す。
func (t retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(req)
	if err != nil || res.StatusCode != http.StatusTooManyRequests || req.GetBody == nil {
		return res, err
	}
	// 待つ秒数が分からないとき、待つと期限を過ぎるときは、送り直さない
	sec, convErr := strconv.Atoi(res.Header.Get("Retry-After"))
	wait := time.Duration(sec) * time.Second
	deadline, hasDeadline := req.Context().Deadline()
	if convErr != nil || (hasDeadline && time.Until(deadline) < wait) {
		return res, nil
	}
	body, bodyErr := req.GetBody()
	if bodyErr != nil {
		return res, nil // 同じ本文を作り直せないので、送り直さない
	}
	_ = res.Body.Close()

	slog.Warn("Slack に呼びすぎと言われたので、待ってから送り直します", "api", path.Base(req.URL.Path), "retry_after", wait)
	select {
	case <-time.After(wait):
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	again := req.Clone(req.Context())
	again.Body = body
	return t.base.RoundTrip(again)
}

// IsRejected は、err が Slack に断られた失敗（トークンの誤りなど）かを返す。ネットワークの失敗なら false。
// やり直しても直らない失敗と、時間をおけば直りうる失敗を分けるのに使う。
func IsRejected(err error) bool {
	_, ok := errors.AsType[slack.SlackErrorResponse](err)
	return ok
}

// toMessage は、Events API の内側のイベントから DM かメンションを取り出す。どちらでもなければ ok は false。
// 照合と本文には e.User と e.Text を使い、e.Message.User は使わない。
// message_changed などの通知では e.User は空だが e.Message.User は本人なので、それを使うと編集やリンク展開のたびにまた答えてしまう。
func toMessage(inner any) (m bot.Message, ok bool) {
	switch e := inner.(type) {
	case *slackevents.AppMentionEvent:
		return bot.Message{Channel: e.Channel, TS: e.TimeStamp, ThreadTS: e.ThreadTimeStamp,
			User: e.User, Text: e.Text, Edited: e.Edited != nil}, true
	case *slackevents.MessageEvent: // DM の編集は user が空の message_changed で届き、bot が捨てる
		return bot.Message{Channel: e.Channel, TS: e.TimeStamp, ThreadTS: e.ThreadTimeStamp,
			User: e.User, Text: e.Text}, true
	}
	return bot.Message{}, false
}
