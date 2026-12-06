// Package bot は、slac の中核。DM かメンション1件を受け、捨てるかを決め、claude に聞いてスレッドに答える。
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
	Channel, TS, User, Text string
	ThreadTS                string // スレッドの中の投稿なら、スレッドの最初の投稿の ts
	Edited                  bool   // 編集された投稿か（編集された投稿には、もう一度は答えない）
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
}

// Bot は、受け取った投稿に答える。状態はここに集める。
type Bot struct {
	cfg    Config
	poster Poster
	asker  Asker

	// mu は、claude を全体で1本ずつ動かす。同じ会話を同時に続けると記録が混ざるため。
	// スレッドごとにしないのは、1人用で同時に聞くことが少なく、ロック1つのほうが単純だから。
	mu sync.Mutex
}

// New は、cfg で動き、poster に書き、asker に聞く Bot を返す。
func New(cfg Config, poster Poster, asker Asker) *Bot {
	return &Bot{cfg: cfg, poster: poster, asker: asker}
}

const (
	// maxErrorRunes は、エラーの文としてスレッドに返す部分の上限。
	maxErrorRunes = 500
	// workingStatus は、claude が動いている間にスレッドに出す印の文。
	// 2026-12 の Slack はこの文を出さず「<App 名> is working」と出す。文を出すようになっても見え方が変わらないよう、英語にしておく。
	workingStatus = "is working…"
)

// Handle は、m を claude に聞き、回答をスレッドに投稿する。答えない投稿なら何もしない。
// claude が終わるまで戻らないので、受け取る側は goroutine で呼ぶ。
func (b *Bot) Handle(ctx context.Context, m Message) {
	question := stripMention(m.Text, b.cfg.BotID)
	if ignored(m, b.cfg.Owner, question) {
		return
	}

	if err := b.poster.React(ctx, m.Channel, m.TS, b.cfg.Reaction); err != nil {
		slog.Warn("リアクションを付けられませんでした", "channel", m.Channel, "ts", m.TS, "reaction", b.cfg.Reaction, "err", err)
	} else {
		// 答え終わったら外す。連続で質問した時に残ったリアクションが「答えていない」の印になる。
		defer b.unreact(ctx, m.Channel, m.TS)
	}

	// 同じスレッドの2通目を1通目と同時に動かすと、2通目は1通目の会話を見つけられないか、同じ記録に混ざって書くので、ロックの中で聞く。
	b.mu.Lock()
	defer b.mu.Unlock()

	thread := threadOf(m)
	resume := m.ThreadTS != ""
	sessionID := sessionIDOf(m.Channel, thread)

	// 作業中の印は、Bot がスレッドに投稿すると消える。投稿できなかったときに残らないよう、終わったら消す。
	b.setStatus(ctx, m.Channel, thread, workingStatus)
	defer b.setStatus(ctx, m.Channel, thread, "")

	// claude が使ったツールは、回答のメッセージにタスクとして書き足す。
	p := newProgress(ctx, b.poster, m.Channel, thread, b.cfg.Owner)
	slog.Info("claude に聞きます", "channel", m.Channel, "thread_ts", thread, "session_id", sessionID, "resume", resume)

	reply, err := b.asker.Ask(ctx, Question{
		Text: question, SessionID: sessionID, Resume: resume,
		SystemPrompt: promptFor(m.Channel, thread), OnTool: p.onTool,
	})
	if err != nil {
		slog.Warn("claude が失敗しました", "channel", m.Channel, "thread_ts", thread, "session_id", sessionID, "err", err)
		if errors.Is(err, context.DeadlineExceeded) {
			reply = "Error: stopped because it did not finish within " + durationText(b.cfg.Timeout)
		} else {
			reply = "Error: " + shorten(err.Error(), maxErrorRunes)
		}
	}

	// ツールを使ったなら、タスクの下に回答を足す。
	if !p.finish(ctx, reply, err == nil) {
		// ツールを使わなかったときと、回答のメッセージに書けなかったときだけ、ふつうに投稿する。
		b.post(ctx, m.Channel, thread, reply)
	}
}

// unreact は、受け付けたときに付けたリアクションを外す。失敗しても回答は出せているので、ログだけ出す。
func (b *Bot) unreact(ctx context.Context, channel, ts string) {
	if err := b.poster.Unreact(ctx, channel, ts, b.cfg.Reaction); err != nil && ctx.Err() == nil {
		slog.Warn("リアクションを外せませんでした", "channel", channel, "ts", ts, "reaction", b.cfg.Reaction, "err", err)
	}
}

// setStatus は、スレッドの作業中の印を status にする。失敗しても回答は出せるので、ログだけ出す。
func (b *Bot) setStatus(ctx context.Context, channel, thread, status string) {
	if err := b.poster.SetStatus(ctx, channel, thread, status); err != nil && ctx.Err() == nil {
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
