package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
)

// testConfig は、テストで使う Bot の設定。答える相手は UOWNER、Bot 自身は UBOT、claude の上限は10分、リアクションは eyes。
var testConfig = Config{Owner: "UOWNER", BotID: "UBOT", Timeout: 10 * time.Minute, Reaction: "eyes"}

// newPoster は、何を頼まれても成功する Poster の偽物を返す。回答のメッセージを始めると stream を返す。
func newPoster(stream *StreamMock) *PosterMock {
	return &PosterMock{
		ReactFunc:     func(context.Context, string, string, string) error { return nil },
		UnreactFunc:   func(context.Context, string, string, string) error { return nil },
		PostFunc:      func(context.Context, string, string, string) error { return nil },
		SetStatusFunc: func(context.Context, string, string, string) error { return nil },
		StartStreamFunc: func(context.Context, string, string, string, []Task) (Stream, error) {
			return stream, nil
		},
	}
}

// newStream は、何を頼まれても成功する Stream の偽物を返す。
func newStream() *StreamMock {
	return &StreamMock{
		UpdateFunc: func(context.Context, []Task) error { return nil },
		FinishFunc: func(context.Context, []Task, string) error { return nil },
	}
}

// newAsker は、tools を順に Question.OnTool に知らせてから、reply と err を返す Asker の偽物を返す。
func newAsker(reply string, err error, tools ...ToolEvent) *AskerMock {
	return &AskerMock{AskFunc: func(_ context.Context, q Question) (string, error) {
		for _, ev := range tools {
			q.OnTool(ev)
		}
		return reply, err
	}}
}

// 偽物に記録された呼び出しから、確かめたい値だけを取り出すための型と関数。ctx や関数は比べない。

type reaction struct{ Channel, TS, Name string }

func reactionsOf(p *PosterMock) []reaction {
	var got []reaction
	for _, c := range p.ReactCalls() {
		got = append(got, reaction{c.Channel, c.Ts, c.Name})
	}
	return got
}

// unreactionsOf は、外したリアクションを、外した順に返す。
func unreactionsOf(p *PosterMock) []reaction {
	var got []reaction
	for _, c := range p.UnreactCalls() {
		got = append(got, reaction{c.Channel, c.Ts, c.Name})
	}
	return got
}

type post struct{ Channel, ThreadTS, Text string }

func postsOf(p *PosterMock) []post {
	var got []post
	for _, c := range p.PostCalls() {
		got = append(got, post{c.Channel, c.ThreadTS, c.Text})
	}
	return got
}

type status struct{ Channel, ThreadTS, Status string }

func statusesOf(p *PosterMock) []status {
	var got []status
	for _, c := range p.SetStatusCalls() {
		got = append(got, status{c.Channel, c.ThreadTS, c.Status})
	}
	return got
}

type finishCall struct {
	Tasks []Task
	Text  string
}

func finishCallsOf(s *StreamMock) []finishCall {
	var got []finishCall
	for _, c := range s.FinishCalls() {
		got = append(got, finishCall{c.Tasks, c.Text})
	}
	return got
}

type question struct {
	Text, SessionID string
	Resume          bool
}

func questionsOf(a *AskerMock) []question {
	var got []question
	for _, c := range a.AskCalls() {
		got = append(got, question{c.Q.Text, c.Q.SessionID, c.Q.Resume})
	}
	return got
}

func TestHandle(t *testing.T) {
	t.Run("スレッドの外の質問には、👀 を付け、新しい会話として claude に聞き、その投稿のスレッドに答える", func(t *testing.T) {
		poster, asker := newPoster(newStream()), newAsker("答えです", nil)

		New(testConfig, poster, asker).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		if diff := cmp.Diff([]reaction{{"D1", "2.0", "eyes"}}, reactionsOf(poster)); diff != "" {
			t.Errorf("リアクション (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]question{{Text: "質問", SessionID: sessionIDOf("D1", "2.0"), Resume: false}}, questionsOf(asker)); diff != "" {
			t.Errorf("claude への質問 (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]post{{"D1", "2.0", "答えです"}}, postsOf(poster)); diff != "" {
			t.Errorf("投稿 (-want +got):\n%s", diff)
		}
	})

	t.Run("設定で変えたリアクションを付ける", func(t *testing.T) {
		poster := newPoster(newStream())
		cfg := testConfig
		cfg.Reaction = "hourglass"

		New(cfg, poster, newAsker("答えです", nil)).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		if diff := cmp.Diff([]reaction{{"D1", "2.0", "hourglass"}}, reactionsOf(poster)); diff != "" {
			t.Errorf("リアクション (-want +got):\n%s", diff)
		}
	})

	t.Run("回答を投稿した後に、付けたリアクションを外す", func(t *testing.T) {
		poster := newPoster(newStream())
		var order []string
		poster.PostFunc = func(context.Context, string, string, string) error { order = append(order, "Post"); return nil }
		poster.UnreactFunc = func(context.Context, string, string, string) error { order = append(order, "Unreact"); return nil }

		New(testConfig, poster, newAsker("答えです", nil)).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		if diff := cmp.Diff([]string{"Post", "Unreact"}, order); diff != "" {
			t.Errorf("投稿とリアクションを外した順 (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]reaction{{"D1", "2.0", "eyes"}}, unreactionsOf(poster)); diff != "" {
			t.Errorf("外したリアクション (-want +got):\n%s", diff)
		}
	})

	t.Run("リアクションを付けられなければ、外そうとしない", func(t *testing.T) {
		poster := newPoster(newStream())
		poster.ReactFunc = func(context.Context, string, string, string) error { return errors.New("already_reacted") }

		New(testConfig, poster, newAsker("答えです", nil)).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		if got := unreactionsOf(poster); len(got) != 0 {
			t.Errorf("外したリアクション = %v, want なし", got)
		}
	})

	t.Run("スレッドの中の返信は、メンションを消し、そのスレッドの会話の続きとして聞く", func(t *testing.T) {
		poster, asker := newPoster(newStream()), newAsker("答えです", nil)

		New(testConfig, poster, asker).Handle(t.Context(), Message{Channel: "C1", TS: "3.0", ThreadTS: "1.0", User: "UOWNER", Text: "<@UBOT> 続き"})

		if diff := cmp.Diff([]question{{Text: "続き", SessionID: sessionIDOf("C1", "1.0"), Resume: true}}, questionsOf(asker)); diff != "" {
			t.Errorf("claude への質問 (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]post{{"C1", "1.0", "答えです"}}, postsOf(poster)); diff != "" {
			t.Errorf("投稿 (-want +got):\n%s", diff)
		}
	})

	t.Run("システムプロンプトには、決まった文に今のスレッドの場所を足す", func(t *testing.T) {
		asker := newAsker("答えです", nil)

		New(testConfig, newPoster(newStream()), asker).Handle(t.Context(), Message{Channel: "C1", TS: "3.0", ThreadTS: "1.0", User: "UOWNER", Text: "続き"})

		got := asker.AskCalls()[0].Q.SystemPrompt
		if !strings.HasPrefix(got, basePrompt) || !strings.Contains(got, "channel C1、thread_ts 1.0") {
			t.Errorf("システムプロンプト = %q, want 決まった文と C1/1.0 の場所", got)
		}
	})

	t.Run("claude に聞いている間は作業中の印を出し、終わったら消す", func(t *testing.T) {
		poster := newPoster(newStream())
		var statusesWhileAsking []status
		asker := &AskerMock{AskFunc: func(context.Context, Question) (string, error) {
			statusesWhileAsking = statusesOf(poster)
			return "答えです", nil
		}}

		New(testConfig, poster, asker).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		if diff := cmp.Diff([]status{{"D1", "2.0", workingStatus}}, statusesWhileAsking); diff != "" {
			t.Errorf("聞いている間の印 (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff([]status{{"D1", "2.0", workingStatus}, {"D1", "2.0", ""}}, statusesOf(poster)); diff != "" {
			t.Errorf("終わった後の印 (-want +got):\n%s", diff)
		}
	})

	t.Run("時間切れなら、止めたことを投稿する", func(t *testing.T) {
		poster := newPoster(newStream())

		New(testConfig, poster, newAsker("", context.DeadlineExceeded)).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		if diff := cmp.Diff([]post{{"D1", "2.0", "Error: stopped because it did not finish within 10 minutes"}}, postsOf(poster)); diff != "" {
			t.Errorf("投稿 (-want +got):\n%s", diff)
		}
	})

	t.Run("claude が失敗したら、エラーの文を投稿する", func(t *testing.T) {
		poster := newPoster(newStream())

		New(testConfig, poster, newAsker("", errors.New("Error: not logged in"))).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		if diff := cmp.Diff([]post{{"D1", "2.0", "Error: Error: not logged in"}}, postsOf(poster)); diff != "" {
			t.Errorf("投稿 (-want +got):\n%s", diff)
		}
	})

	t.Run("claude が失敗したら、エラーの文を500字までにして投稿する", func(t *testing.T) {
		poster := newPoster(newStream())
		long := strings.Repeat("a", maxErrorRunes+1)

		New(testConfig, poster, newAsker("", errors.New(long))).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		want := "Error: " + strings.Repeat("a", maxErrorRunes) + "…"
		if diff := cmp.Diff([]post{{"D1", "2.0", want}}, postsOf(poster)); diff != "" {
			t.Errorf("投稿 (-want +got):\n%s", diff)
		}
	})

	t.Run("回答を投稿できなければ、エラーの文を1回だけ投稿し直す", func(t *testing.T) {
		poster := newPoster(newStream())
		poster.PostFunc = func(context.Context, string, string, string) error { return errors.New("msg_too_long") }

		New(testConfig, poster, newAsker("答えです", nil)).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		want := []post{
			{"D1", "2.0", "答えです"},
			{"D1", "2.0", "Error: could not post the answer (msg_too_long)"},
		}
		if diff := cmp.Diff(want, postsOf(poster)); diff != "" {
			t.Errorf("投稿 (-want +got):\n%s", diff)
		}
	})
}

// TestHandleIgnores は、答えない投稿には、リアクションも作業中の印も付けず、claude にも聞かず、投稿もしないことを確かめる。
func TestHandleIgnores(t *testing.T) {
	for _, tt := range []struct {
		name string
		m    Message
	}{
		{"オーナー以外の投稿", Message{Channel: "D1", TS: "2.0", User: "UOTHER", Text: "質問"}},
		{"投稿した人が空の通知（Bot の回答の編集や削除など）", Message{Channel: "D1", TS: "2.0", Text: "直した"}},
		{"編集した投稿", Message{Channel: "C1", TS: "2.0", User: "UOWNER", Text: "<@UBOT> 質問", Edited: true}},
		{"メンションだけで、質問がない投稿", Message{Channel: "C1", TS: "2.0", User: "UOWNER", Text: "<@UBOT> "}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			poster, asker := newPoster(newStream()), newAsker("答えです", nil)

			New(testConfig, poster, asker).Handle(t.Context(), tt.m)

			if n := len(poster.ReactCalls()) + len(poster.SetStatusCalls()) + len(asker.AskCalls()) + len(poster.PostCalls()); n != 0 {
				t.Errorf("答えないはずが、%d 回 Slack か claude を呼んだ", n)
			}
		})
	}
}

// TestHandleWithTools は、claude がツールを使ったときの答え方を確かめる。
// タスクを Slack にどう書くかは progress_test.go、タスクの中身は tasklist_test.go で確かめる。
func TestHandleWithTools(t *testing.T) {
	tools := []ToolEvent{{ID: "u1", Name: "Bash"}, {ID: "u1", Done: true}}

	t.Run("チャンネルでは読む人をオーナーにして回答のメッセージを始め、タスクの下に回答を足す。ふつうの投稿はしない", func(t *testing.T) {
		stream := newStream()
		poster := newPoster(stream)

		New(testConfig, poster, newAsker("答えです", nil, tools...)).Handle(t.Context(), Message{Channel: "C1", TS: "2.0", User: "UOWNER", Text: "<@UBOT> 質問"})

		start := poster.StartStreamCalls()
		if len(start) != 1 || start[0].Channel != "C1" || start[0].ThreadTS != "2.0" || start[0].Recipient != "UOWNER" {
			t.Errorf("回答のメッセージを始めた呼び出し = %+v, want C1/2.0 に UOWNER あてで1回", start)
		}
		if finish := stream.FinishCalls(); len(finish) != 1 || finish[0].Text != "答えです" {
			t.Errorf("回答のメッセージを確定した呼び出し = %+v, want 答えですで1回", finish)
		}
		if posts := postsOf(poster); len(posts) != 0 {
			t.Errorf("ふつうの投稿 = %+v, want なし", posts)
		}
	})

	t.Run("claude が失敗したら、終わっていないタスクを失敗にし、エラーの文を回答のメッセージに足す", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			stream := newStream()
			asker := &AskerMock{AskFunc: func(_ context.Context, q Question) (string, error) {
				q.OnTool(ToolEvent{ID: "u1", Name: "Bash"})
				synctest.Wait() // 回答のメッセージを始めてから、時間切れになる
				return "", context.DeadlineExceeded
			}}

			New(testConfig, newPoster(stream), asker).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

			want := []finishCall{{Tasks: []Task{{ID: "t1", Title: "Bash", Status: TaskFailed}}, Text: "Error: stopped because it did not finish within 10 minutes"}}
			if diff := cmp.Diff(want, finishCallsOf(stream)); diff != "" {
				t.Errorf("回答のメッセージを確定した呼び出し (-want +got):\n%s", diff)
			}
		})
	})

	t.Run("回答のメッセージを始められなければ、回答をふつうに投稿する", func(t *testing.T) {
		poster := newPoster(newStream())
		poster.StartStreamFunc = func(context.Context, string, string, string, []Task) (Stream, error) {
			return nil, errors.New("not_allowed")
		}

		New(testConfig, poster, newAsker("答えです", nil, tools...)).Handle(t.Context(), Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"})

		if diff := cmp.Diff([]post{{"D1", "2.0", "答えです"}}, postsOf(poster)); diff != "" {
			t.Errorf("投稿 (-want +got):\n%s", diff)
		}
	})
}

func TestSessionIDOf(t *testing.T) {
	t.Run("UUID v5 で、いつ計算しても同じ ID になる", func(t *testing.T) {
		// Python の uuid.uuid5(UUID("d50a8d92-7fda-483a-b017-d18d7ccb9b9f"), "C1/1.0") で計算した値
		if got, want := sessionIDOf("C1", "1.0"), "2567c9e5-59ea-5d03-8a97-b2021784c092"; got != want {
			t.Errorf("sessionIDOf(C1, 1.0) = %q, want %q", got, want)
		}
	})

	t.Run("スレッドかチャンネルが違えば、別の ID になる", func(t *testing.T) {
		id := sessionIDOf("C1", "1.0")
		if sessionIDOf("C1", "2.0") == id || sessionIDOf("C2", "1.0") == id {
			t.Errorf("別のスレッドが同じ ID %q になった", id)
		}
	})
}

func TestStripMention(t *testing.T) {
	for _, tt := range []struct{ text, want string }{
		{"<@UBOT> 質問です", "質問です"},
		{"  質問です <@UBOT>\n", "質問です"},
		{"<@UOTHER> と <@UBOT> の違い", "<@UOTHER> と  の違い"}, // ほかの人へのメンションは残す
		{"<@UBOT>", ""},
	} {
		if got := stripMention(tt.text, "UBOT"); got != tt.want {
			t.Errorf("stripMention(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}

func TestDurationText(t *testing.T) {
	for _, tt := range []struct {
		d    time.Duration
		want string
	}{
		{10 * time.Minute, "10 minutes"},
		{time.Minute, "1 minute"},
		{90 * time.Second, "1m30s"}, // 分で割り切れなければ Go の書き方
		{30 * time.Second, "30s"},
	} {
		if got := durationText(tt.d); got != tt.want {
			t.Errorf("durationText(%v) = %q, want %q", tt.d, got, tt.want)
		}
	}
}
