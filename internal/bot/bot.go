// Package bot は、slac の中核。DM かメンションを受け、捨てるかを決め、スレッドごとに届いた順に claude に聞いてスレッドに答える。
// Slack も claude の起動の仕方も知らず、外とは Poster と Asker を通してだけやり取りする。
package bot

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Message は、DM かメンション1件のうち、答えるのに使う部分。
type Message struct {
	Channel, User, Text string
	TS                  string // この投稿の ts（Slack が投稿に付ける ID。時刻の形をしていて、チャンネルの中で投稿を見分ける）
	ThreadTS            string // スレッドの中の投稿なら、スレッドの最初の投稿の ts。スレッドの外なら空
	Edited              bool   // 編集された投稿か（編集された投稿には、もう一度は答えない）
}

// テストで使う Poster、Stream、Asker の偽物（mock_test.go）を作る。インターフェースを変えたら make generate で作り直す。
//go:generate go tool -modfile=../../go.tool.mod moq -rm -out mock_test.go . Poster Stream Asker

// Poster は、Slack に書く。
type Poster interface {
	// React は、channel の ts の投稿にリアクション name を付ける。
	React(ctx context.Context, channel, ts, name string) error
	// Unreact は、channel の ts の投稿から、Bot が付けたリアクション name を外す。
	Unreact(ctx context.Context, channel, ts, name string) error
	// SetStatus は、channel の threadTS のスレッドに作業中の印を出す。status が空なら消す。Bot がスレッドに投稿しても消える。
	SetStatus(ctx context.Context, channel, threadTS, status string) error
	// StartStream は、channel の threadTS のスレッドに、あとから書き足せる回答のメッセージを tasks で始める。
	// recipient は、そのメッセージを読む人のユーザー ID（チャンネルで要る）。
	StartStream(ctx context.Context, channel, threadTS, recipient string, tasks []Task) (Stream, error)
	// Post は、channel の threadTS のスレッドに text を投稿する。長すぎる text は、実装が切り詰める。
	Post(ctx context.Context, channel, threadTS, text string) error
}

// Asker は、claude に聞く。時間切れなら context.DeadlineExceeded を返す。
type Asker interface {
	Ask(ctx context.Context, q Question) (reply string, err error)
}

// Question は、claude への質問1つ。
type Question struct {
	Text      string // 質問の本文
	SessionID string // この会話の session ID
	// Resume なら SessionID の会話の続きとして聞き、その会話が見つからなければ SessionID で新しく始める。
	// Resume でなければ、SessionID で新しく始める。
	Resume       bool
	SystemPrompt string // claude の既定のシステムプロンプトの後ろに足す文
	// OnTool には、claude がツールを使い始めたときと使い終わったときに知らせる（nil なら知らせない）。
	// claude の出力を読みながら呼ぶので、待たずに戻る。Ask が戻った後は呼ばない。
	OnTool func(ToolEvent)
}

// Config は、Bot の設定。
type Config struct {
	Owner    string        // 答える相手（SLACK_OWNER_ID）
	BotID    string        // Bot 自身のユーザー ID（メンションを消すのに使う）
	Timeout  time.Duration // Asker の上限。時間切れの文に出す
	Reaction string        // 受け付けた投稿に付けるリアクションの絵文字の名前（SLAC_REACTION）
	// MaxConcurrency は、全体で同時に動かす claude の数の上限（SLAC_MAX_CONCURRENCY）。1 未満なら1にする。
	MaxConcurrency int
}

// job は、受け付けた質問1つ。
type job struct {
	ctx      context.Context // Handle に渡った ctx。切れたら claude を止め、まだ始めていなければ始めない
	m        Message
	question string // メンションを消した本文
	// answered には、答え終わったら true を、止めるときに始めずに捨てたら false を、1回だけ送る。
	answered chan bool
}

// Bot は、受け取った投稿に答える。状態はここに集める。
type Bot struct {
	cfg    Config
	poster Poster
	asker  Asker

	// slots は、claude を動かしている数だけ埋まる。容量が、全体で同時に動かす数の上限。
	slots chan struct{}

	// mu は、queues を守る。Handle（受け取る goroutine）と、スレッドごとの worker が触るため。
	mu sync.Mutex
	// queues は、スレッド（channel/thread）ごとの、まだ始めていない質問の列。worker が動いているスレッドだけが入る。
	// 同じスレッドの質問は、その worker が1つずつ、届いた順に答える。
	// 同じ会話を2本の claude で同時に続けると、後の claude は前の会話を見つけられないか、同じ記録に混ざって書くため。
	queues map[string][]*job

	wg sync.WaitGroup // worker と、リアクションを扱う goroutine。Wait で待つ
}

// New は、cfg で動き、poster に書き、asker に聞く Bot を返す。
func New(cfg Config, poster Poster, asker Asker) *Bot {
	return &Bot{
		cfg: cfg, poster: poster, asker: asker,
		slots:  make(chan struct{}, max(cfg.MaxConcurrency, 1)),
		queues: map[string][]*job{},
	}
}

// Handle は、m をそのスレッドの列に積んで、すぐ戻る。答えない投稿なら何もしない。
// 受け取った順に呼ぶ（同じスレッドの質問は、積んだ順に答える）。
// ctx が切れたら、動いている claude を止めて、止めたことをスレッドに書く。まだ始めていない質問は始めない。
func (b *Bot) Handle(ctx context.Context, m Message) {
	question := stripMention(m.Text, b.cfg.BotID)
	if ignored(m, b.cfg.Owner, question) {
		return
	}

	j := &job{ctx: ctx, m: m, question: question, answered: make(chan bool, 1)}
	b.wg.Go(func() { b.mark(j) })
	b.enqueue(j)
}

// Wait は、受け付けた質問をすべて片付けるまで待つ。止めるときに、Handle に渡した ctx を切ってから呼ぶ
// （切らずに呼ぶと、列が空になるまで答え続ける）。Handle を呼び終えてから呼ぶ。
func (b *Bot) Wait() {
	b.wg.Wait()
}

// mark は、受け付けた印のリアクションを付け、答え終わったら外す。止めるときに始めなかった質問には、答えていない印として残す。
// Slack に書くのも answered を待つ間も Handle を待たせないよう、別の goroutine で動く。
func (b *Bot) mark(j *job) {
	ctx := context.WithoutCancel(j.ctx) // 止めた後も、答えた質問のリアクションを外せるように
	if err := b.poster.React(ctx, j.m.Channel, j.m.TS, b.cfg.Reaction); err != nil {
		slog.Warn("リアクションを付けられませんでした", "channel", j.m.Channel, "ts", j.m.TS, "reaction", b.cfg.Reaction, "err", err)
		return
	}
	// 答え終わったら外す。連続で質問した時に残ったリアクションが「答えていない」の印になる。
	if <-j.answered {
		b.unreact(ctx, j.m.Channel, j.m.TS)
	}
}

// unreact は、受け付けたときに付けたリアクションを外す。失敗しても回答は出せているので、ログだけ出す。
func (b *Bot) unreact(ctx context.Context, channel, ts string) {
	if err := b.poster.Unreact(ctx, channel, ts, b.cfg.Reaction); err != nil {
		slog.Warn("リアクションを外せませんでした", "channel", channel, "ts", ts, "reaction", b.cfg.Reaction, "err", err)
	}
}

// enqueue は、j をそのスレッドの列に積む。そのスレッドの worker が動いていなければ始める。
func (b *Bot) enqueue(j *job) {
	key := j.m.Channel + "/" + threadOf(j.m)
	b.mu.Lock()
	defer b.mu.Unlock()
	q, working := b.queues[key]
	b.queues[key] = append(q, j)
	if !working {
		b.wg.Go(func() { b.work(key) })
	}
}

// work は、key のスレッドの worker。列から質問を1つずつ取り出して答え、列が空になったら終わる。
func (b *Bot) work(key string) {
	for {
		j, ok := b.next(key)
		if !ok {
			return
		}
		j.answered <- b.answer(j)
	}
}

// next は、key のスレッドの列から次の質問を取り出す。列が空なら、列を消して（worker が終わる印）false を返す。
// 消すのと積むのを同じロックの中で行うので、積んだ質問を、終わりかけの worker が取りこぼすことはない。
func (b *Bot) next(key string) (*job, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.queues[key]
	if len(q) == 0 {
		delete(b.queues, key)
		return nil, false
	}
	b.queues[key] = q[1:]
	return q[0], true
}

const (
	// maxErrorRunes は、エラーの文としてスレッドに返す部分の上限。
	maxErrorRunes = 500
	// workingStatus は、claude が動いている間にスレッドに出す印の文。
	// 2026-12 の Slack はこの文を出さず「<App 名> is working」と出す。文を出すようになっても見え方が変わらないよう、英語にしておく。
	workingStatus = "is working…"
	// stoppedText は、答えている途中で slac を止めたときに、回答の代わりに返す文。
	stoppedText = "Error: stopped because slac was shut down. Reply in this thread to continue."
)

// answer は、j を claude に聞き、回答をスレッドに投稿する。止めるときで、始めなかったら false を返す。
func (b *Bot) answer(j *job) bool {
	if !b.acquire(j.ctx) {
		return false
	}
	defer func() { <-b.slots }()

	m := j.m
	thread := threadOf(m)
	resume := m.ThreadTS != ""
	sessionID := sessionIDOf(m.Channel, thread)
	// Slack には、止めるときにも切れない ctx で書く。止めた後に、止めたことを書いて回答のメッセージを確定するため。
	// 止まらない書き込みは、slackio の HTTP の期限が止める。
	ctx := context.WithoutCancel(j.ctx)

	// 作業中の印は、Bot がスレッドに投稿すると消える。投稿できなかったときに残らないよう、終わったら消す。
	b.setStatus(ctx, m.Channel, thread, workingStatus)
	defer b.setStatus(ctx, m.Channel, thread, "")

	// claude が使ったツールは、回答のメッセージにタスクとして書き足す。
	p := newProgress(ctx, b.poster, m.Channel, thread, b.cfg.Owner)
	slog.Info("claude に聞きます", "channel", m.Channel, "thread_ts", thread, "session_id", sessionID, "resume", resume)

	reply, err := b.asker.Ask(j.ctx, Question{
		Text: j.question, SessionID: sessionID, Resume: resume,
		SystemPrompt: promptFor(m.Channel, thread), OnTool: p.onTool,
	})
	if err != nil {
		slog.Warn("claude が失敗しました", "channel", m.Channel, "thread_ts", thread, "session_id", sessionID, "err", err)
		switch {
		case j.ctx.Err() != nil:
			reply = stoppedText
		case errors.Is(err, context.DeadlineExceeded):
			reply = "Error: stopped because it did not finish within " + durationText(b.cfg.Timeout)
		default:
			reply = "Error: " + shorten(err.Error(), maxErrorRunes)
		}
	}

	// ツールを使ったなら、タスクの下に回答を足す。
	if !p.finish(ctx, reply, err == nil) {
		// ツールを使わなかったときと、回答のメッセージに書けなかったときだけ、ふつうに投稿する。
		b.post(ctx, m.Channel, thread, reply)
	}
	return true
}

// acquire は、claude を動かす枠が空くまで待って、1つ取る。待つ間に ctx が切れたら、取らずに false を返す（止めるので始めない）。
func (b *Bot) acquire(ctx context.Context) bool {
	select {
	case b.slots <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	if ctx.Err() != nil { // 枠が空いたのと切れたのが同時なら、select はどちらを選ぶか決まらないので、ここで見直す
		<-b.slots
		return false
	}
	return true
}

// setStatus は、スレッドの作業中の印を status にする。失敗しても回答は出せるので、ログだけ出す。
func (b *Bot) setStatus(ctx context.Context, channel, thread, status string) {
	if err := b.poster.SetStatus(ctx, channel, thread, status); err != nil {
		slog.Warn("作業中の印を変えられませんでした", "channel", channel, "thread_ts", thread, "status", status, "err", err)
	}
}

// post は、text をスレッドに投稿する。失敗したら、何も返らないままにしないよう、短いエラー文を1回だけ投稿し直す。
// 空の回答は Slack が断るので、エラー文の投稿になる（claude の回答が空かどうかはわざと見ない）。
func (b *Bot) post(ctx context.Context, channel, thread, text string) {
	if err := b.poster.Post(ctx, channel, thread, text); err != nil {
		slog.Error("回答を投稿できませんでした", "channel", channel, "thread_ts", thread, "err", err)
		if err := b.poster.Post(ctx, channel, thread, "Error: could not post the answer ("+err.Error()+")"); err != nil {
			slog.Error("エラーの文も投稿できませんでした", "channel", channel, "thread_ts", thread, "err", err)
		}
	}
}

// stripMention は、本文から Bot へのメンション（<@Bot の ID>）だけを消し、前後の空白を取る。
func stripMention(text, botID string) string {
	return strings.TrimSpace(strings.ReplaceAll(text, "<@"+botID+">", ""))
}

// ignored は、答えない投稿かを返す。Bot 自身の回答や、user が空の編集・削除の通知も、ここで捨てる。
func ignored(m Message, owner, question string) bool {
	return m.User == "" || m.User != owner || m.Edited || question == ""
}

// threadOf は、返信先のスレッドの ts を返す。スレッドの外の投稿なら、その投稿からスレッドを始める。
func threadOf(m Message) string {
	if m.ThreadTS != "" {
		return m.ThreadTS
	}
	return m.TS
}

// sessionNamespace は、session ID を作るときの名前空間（UUID v5 の namespace）。slac で決めた乱数。
var sessionNamespace = uuid.MustParse("d50a8d92-7fda-483a-b017-d18d7ccb9b9f")

// sessionIDOf は、channel の thread のスレッドで使う claude の session ID（UUID v5）を返す。
// 同じスレッドなら、いつ呼んでも（起動し直した後でも）同じ ID になるので、スレッドと会話の対応を保存しなくてよい。
func sessionIDOf(channel, thread string) string {
	return uuid.NewSHA1(sessionNamespace, []byte(channel+"/"+thread)).String()
}

// basePrompt は、システムプロンプトのうち、どの質問でも同じ部分。Slack から答えていることを claude に伝える決まった文。
//
//go:embed system-prompt.md
var basePrompt string

// promptFor は、Asker に渡すシステムプロンプトを返す。決まった文に、今のスレッドの場所を足す。
// 場所が分かれば、claude は Slack の読み取りのツールで、スレッドの前の流れやほかの人の発言を読める。
func promptFor(channel, thread string) string {
	return basePrompt + "- 今のスレッド：channel " + channel + "、thread_ts " + thread +
		"。前の流れやほかの人の発言が要るときは、Slack の読み取りのツールでこのスレッドを読む。\n"
}

// durationText は、d を「10 minutes」のように英語で書く。分で割り切れなければ 1m30s のような Go の書き方にする。
func durationText(d time.Duration) string {
	if d == time.Minute {
		return "1 minute"
	}
	if d > time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
	return d.String()
}

func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
