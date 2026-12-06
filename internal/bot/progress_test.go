package bot

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
)

// startStreamCall は、回答のメッセージを始めた呼び出しのうち、確かめたい値。
type startStreamCall struct {
	Channel, ThreadTS, Recipient string
	Tasks                        []Task
}

func startStreamCallsOf(p *PosterMock) []startStreamCall {
	var got []startStreamCall
	for _, c := range p.StartStreamCalls() {
		got = append(got, startStreamCall{c.Channel, c.ThreadTS, c.Recipient, c.Tasks})
	}
	return got
}

// updatesOf は、書き足したタスクを、呼び出しごとに返す。
func updatesOf(s *StreamMock) [][]Task {
	var got [][]Task
	for _, c := range s.UpdateCalls() {
		got = append(got, c.Tasks)
	}
	return got
}

// startedProgress は、ツール u1（Bash）を使い始めた後の progress を返す。
// 書く goroutine は、回答のメッセージを始めて（始めようとして）、flushInterval の休みに入っている。synctest.Test の中で呼ぶ。
func startedProgress(t *testing.T, poster *PosterMock) *progress {
	t.Helper()
	p := newProgress(t.Context(), poster, "D1", "2.0", "UOWNER")
	p.onTool(ToolEvent{ID: "u1", Name: "Bash"})
	synctest.Wait()
	return p
}

// TestProgress は、タスクを Slack にいつ、どう書くかを確かめる。タスクの中身（足し方、上限、そろえ方）は tasklist_test.go で確かめる。
// 書く goroutine と flushInterval の待ちは、testing/synctest の中で動かす。synctest.Wait で書く goroutine が止まるまで待ち、
// time.Sleep で偽物の時計を進めるので、決まった順で、実際には待たずに確かめられる。
// 書く goroutine が残ると synctest.Test がデッドロックとして失敗するので、書く goroutine を始めたケースは、最後に finish を呼ぶ。
func TestProgress(t *testing.T) {
	t.Run("ツールを使わなければ、回答のメッセージを始めず、false を返す", func(t *testing.T) {
		poster := newPoster(newStream())
		p := newProgress(t.Context(), poster, "D1", "2.0", "UOWNER")

		ok := p.finish(t.Context(), "答えです", true)

		if ok {
			t.Error("finish = true, want false（呼び出し側がふつうに投稿する）")
		}
		if n := len(poster.StartStreamCalls()); n != 0 {
			t.Errorf("回答のメッセージを %d 回始めた, want 0 回", n)
		}
	})

	t.Run("ツールを使い始めたら、flushInterval を待たずにスレッドに回答のメッセージを始め、そのツールのタスクを出す", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			poster := newPoster(newStream())
			p := newProgress(t.Context(), poster, "C1", "2.0", "UOWNER")

			p.onTool(ToolEvent{ID: "u1", Name: "Bash"})
			synctest.Wait() // 時計は進めない

			want := []startStreamCall{{"C1", "2.0", "UOWNER", []Task{{ID: "t1", Title: "Bash", Status: TaskRunning}}}}
			if diff := cmp.Diff(want, startStreamCallsOf(poster)); diff != "" {
				t.Errorf("回答のメッセージを始めた呼び出し (-want +got):\n%s", diff)
			}
			p.finish(t.Context(), "答えです", true)
		})
	})

	t.Run("始めた後に変わったタスクは、flushInterval に1回、まとめて書き足す", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stream := newStream()
			p := startedProgress(t, newPoster(stream))

			p.onTool(ToolEvent{ID: "u1", Done: true})
			p.onTool(ToolEvent{ID: "u2", Name: "Read"})
			synctest.Wait()
			before := updatesOf(stream)
			time.Sleep(flushInterval)
			synctest.Wait()

			if len(before) != 0 {
				t.Errorf("flushInterval がたつ前に書き足した: %+v", before)
			}
			want := [][]Task{{{ID: "t1", Title: "Bash", Status: TaskDone}, {ID: "t2", Title: "Read", Status: TaskRunning}}}
			if diff := cmp.Diff(want, updatesOf(stream)); diff != "" {
				t.Errorf("書き足したタスク (-want +got):\n%s", diff)
			}
			p.finish(t.Context(), "答えです", true)
		})
	})

	t.Run("答え終わったら、まだ書いていないタスクと回答の文を足して確定し、true を返す", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stream := newStream()
			p := startedProgress(t, newPoster(stream))
			p.onTool(ToolEvent{ID: "u1", Done: true, Failed: true})

			ok := p.finish(t.Context(), "答えです", true)

			if !ok {
				t.Error("finish = false, want true")
			}
			want := []finishCall{{Tasks: []Task{{ID: "t1", Title: "Bash", Status: TaskFailed}}, Text: "答えです"}}
			if diff := cmp.Diff(want, finishCallsOf(stream)); diff != "" {
				t.Errorf("確定の呼び出し (-want +got):\n%s", diff)
			}
		})
	})

	t.Run("回答が出たら、終わりを見ていないタスクは完了にする", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stream := newStream()
			p := startedProgress(t, newPoster(stream))

			p.finish(t.Context(), "答えです", true)

			want := []finishCall{{Tasks: []Task{{ID: "t1", Title: "Bash", Status: TaskDone}}, Text: "答えです"}}
			if diff := cmp.Diff(want, finishCallsOf(stream)); diff != "" {
				t.Errorf("確定の呼び出し (-want +got):\n%s", diff)
			}
		})
	})

	t.Run("失敗で終わったら（時間切れなど）、終わりを見ていないタスクは失敗にし、エラーの文を足す", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stream := newStream()
			p := startedProgress(t, newPoster(stream))

			p.finish(t.Context(), "Error: stopped because it did not finish within 10 minutes", false)

			want := []finishCall{{Tasks: []Task{{ID: "t1", Title: "Bash", Status: TaskFailed}}, Text: "Error: stopped because it did not finish within 10 minutes"}}
			if diff := cmp.Diff(want, finishCallsOf(stream)); diff != "" {
				t.Errorf("確定の呼び出し (-want +got):\n%s", diff)
			}
		})
	})

	t.Run("回答のメッセージを始められなければ、それ以降は Slack に書かず、false を返す", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stream := newStream()
			poster := newPoster(stream)
			poster.StartStreamFunc = func(context.Context, string, string, string, []Task) (Stream, error) {
				return nil, errors.New("not_allowed")
			}
			p := startedProgress(t, poster)

			p.onTool(ToolEvent{ID: "u1", Done: true})
			time.Sleep(flushInterval)
			synctest.Wait()
			ok := p.finish(t.Context(), "答えです", true)

			if ok {
				t.Error("finish = true, want false（呼び出し側がふつうに投稿する）")
			}
			if n := len(poster.StartStreamCalls()); n != 1 {
				t.Errorf("回答のメッセージを始めようとした回数 = %d, want 1", n)
			}
			if n := len(stream.UpdateCalls()) + len(stream.FinishCalls()); n != 0 {
				t.Errorf("失敗した後に %d 回書いた, want 0 回", n)
			}
		})
	})

	t.Run("書き足せなければ、それ以降は Slack に書かず、false を返す", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stream := newStream()
			stream.UpdateFunc = func(context.Context, []Task) error { return errors.New("message_not_in_streaming_state") }
			p := startedProgress(t, newPoster(stream))
			p.onTool(ToolEvent{ID: "u1", Done: true})
			time.Sleep(flushInterval)
			synctest.Wait() // ここで書き足しに失敗する

			p.onTool(ToolEvent{ID: "u2", Name: "Read"})
			time.Sleep(flushInterval)
			synctest.Wait()
			ok := p.finish(t.Context(), "答えです", true)

			if ok {
				t.Error("finish = true, want false（呼び出し側がふつうに投稿する）")
			}
			if n := len(stream.UpdateCalls()); n != 1 {
				t.Errorf("書き足そうとした回数 = %d, want 1", n)
			}
			if n := len(stream.FinishCalls()); n != 0 {
				t.Errorf("失敗した後に %d 回確定しようとした, want 0 回", n)
			}
		})
	})

	t.Run("タスクの下に回答を足せなければ、false を返す", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stream := newStream()
			stream.FinishFunc = func(context.Context, []Task, string) error { return errors.New("message_not_in_streaming_state") }
			p := startedProgress(t, newPoster(stream))

			ok := p.finish(t.Context(), "答えです", true)

			if ok {
				t.Error("finish = true, want false（呼び出し側がふつうに投稿する）")
			}
		})
	})
}
