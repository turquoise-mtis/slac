// Package slackio は、Slack とやり取りする唯一のパッケージ。
// Socket Mode でつなぎ、DM とメンションを bot.Message にして渡し（slackio.go）、
// bot.Poster として投稿、リアクション、作業中の印（post.go）と、回答のストリーミング（stream.go）をする。
package slackio

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"

	"github.com/turquoise-mtis/slac/internal/bot"
)

// Conn は、Slack とのつながり。
type Conn struct {
	api    *slack.Client
	sm     *socketmode.Client
	teamID string // AuthTest が auth.test で取る。チャンネルでストリーミングするときに要る
}

// New は、appToken（xapp-）で Socket Mode につなぎ、botToken（xoxb-）で Web API を呼ぶ Conn を返す。
func New(appToken, botToken string) *Conn {
	// slack-go の既定の http.Client には期限がない。投稿が止まると Bot の全体のロックが外れないので、期限を付ける。
	api := slack.New(botToken, slack.OptionAppLevelToken(appToken), slack.OptionHTTPClient(&http.Client{Timeout: 30 * time.Second}))
	return &Conn{api: api, sm: socketmode.New(api)}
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

// Run は、Socket Mode でつなぎ、届いた DM とメンションを1件ずつ goroutine で handle に渡す。
// 切れても自分で張り直し、ctx が切れるか、トークンが無効などでやり直しても無駄なときだけ戻る（nil は返さない）。
func (c *Conn) Run(ctx context.Context, handle func(context.Context, bot.Message)) error {
	go c.receive(ctx, handle)
	return c.sm.RunContext(ctx)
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
				go handle(ctx, m)
			}
		}
	}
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
