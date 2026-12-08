package bot

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Stream は、書き足している途中の回答のメッセージ。
type Stream interface {
	// Update は、タスクを足すか、タスクの状態を変える（ID が同じなら同じタスク）。
	Update(ctx context.Context, tasks []Task) error
	// Finish は、tasks を反映し、回答の文 text を足して、メッセージを確定する。長すぎる text は、実装が切り詰める。
	// 文を書けなかったときだけエラーを返す。
	Finish(ctx context.Context, tasks []Task, text string) error
}

// progress は、1つの質問の途中経過（claude が使ったツール）を、スレッドの回答のメッセージにタスクとして書き足す。
// 最初のツールでメッセージを始め、書き足しは flushInterval に1回にまとめる。
// Slack への書き込みに一度失敗したら、それ以降は書かない（回答は、呼び出し側がふつうに投稿する）。
// タスクの中身は taskList が扱い、progress は Slack に書く段取り（書く goroutine、書く間隔、止め方）だけを受け持つ。
type progress struct {
	ctx                        context.Context // 書く goroutine が Slack に書くときの ctx（質問1つの間だけ使う）
	poster                     Poster
	channel, thread, recipient string

	// mu は、下の4つを守る。onTool（claude の出力を読む goroutine）、書く goroutine、finish が触るため。
	mu      sync.Mutex
	tasks   taskList // タスクの帳簿
	started bool     // 書く goroutine を始めたか
	stream  Stream   // 始めた回答のメッセージ。nil なら、まだ始めていない
	broken  bool     // Slack への書き込みに失敗した

	wake chan struct{} // 書くものができたことを、書く goroutine に知らせる
	stop chan struct{} // 書く goroutine を止める
	done chan struct{} // 書く goroutine が終わった
}

func newProgress(ctx context.Context, poster Poster, channel, thread, recipient string) *progress {
	return &progress{
		ctx: ctx, poster: poster, channel: channel, thread: thread, recipient: recipient,
		tasks: newTaskList(),
		wake:  make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
	}
}

// onTool は、ツールの始めと終わりをタスクに反映し、書く goroutine を起こす。Slack には書かないので、すぐ戻る。
func (p *progress) onTool(ev ToolEvent) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.tasks.apply(ev) {
		return // タスクが変わらなければ、書くものはない
	}

	if !p.started {
		p.started = true
		go p.loop()
	}
	select {
	case p.wake <- struct{}{}:
	default: // もう起こしてある
	}
}

// flushInterval は、1つの回答の途中経過を指定時間でまとめてから Slack に渡すための値。
// chat.appendStream の回数の上限は、同時に動く回答を合わせて数えるので、slackio が全体で間を空けて守る。
const flushInterval = 2 * time.Second

// loop は、起こされるたびに変わったタスクを Slack に書き、次に書くまで flushInterval 待つ。finish に止められたら、すぐ終わる。
func (p *progress) loop() {
	defer close(p.done)
	for {
		select {
		case <-p.stop:
			return
		case <-p.wake:
		}
		p.flush(p.ctx)
		select {
		case <-p.stop:
			return
		case <-time.After(flushInterval):
		}
	}
}

// flush は、まだ書いていないタスクを Slack に書く。最初の1回はメッセージを始める。
func (p *progress) flush(ctx context.Context) {
	// 更新対象の task 抽出中は tasklist の更新をロックする
	p.mu.Lock()
	if p.broken {
		p.mu.Unlock()
		return
	}
	tasks, stream := p.tasks.takeChanged(), p.stream
	p.mu.Unlock()

	if len(tasks) == 0 {
		return
	}

	var err error
	if stream == nil {
		stream, err = p.poster.StartStream(ctx, p.channel, p.thread, p.recipient, tasks)
	} else {
		err = stream.Update(ctx, tasks)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.broken = true
		slog.Warn("途中経過を書けませんでした。回答はふつうに投稿します", "channel", p.channel, "thread_ts", p.thread, "err", err)
		return
	}
	p.stream = stream
}

// finish は、タスクの下に回答の文 text を足して、回答のメッセージを確定する。確定できたら true を返す。
// ツールを使わなかったとき、Slack への書き込みに失敗したときは false を返すので、呼び出し側がふつうに投稿する。
// 終わっていないタスクは、ok なら完了、そうでなければ失敗にする。
func (p *progress) finish(ctx context.Context, text string, ok bool) bool {
	p.mu.Lock()
	started := p.started
	p.mu.Unlock()
	if !started {
		return false
	}
	close(p.stop)
	<-p.done // ここから先は、ほかに Slack に書く goroutine はない

	p.mu.Lock()
	p.tasks.finishRunning(ok)
	tasks, stream, broken := p.tasks.takeChanged(), p.stream, p.broken
	p.mu.Unlock()
	if broken {
		return false
	}

	if stream == nil { // 書く goroutine が一度も書かないうちに終わった
		var err error
		if stream, err = p.poster.StartStream(ctx, p.channel, p.thread, p.recipient, tasks); err != nil {
			slog.Warn("途中経過を書けませんでした。回答はふつうに投稿します", "channel", p.channel, "thread_ts", p.thread, "err", err)
			return false
		}
		tasks = nil
	}
	if err := stream.Finish(ctx, tasks, text); err != nil {
		slog.Warn("途中経過の下に回答を書けませんでした。回答はふつうに投稿します", "channel", p.channel, "thread_ts", p.thread, "err", err)
		return false
	}
	return true
}
