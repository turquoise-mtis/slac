package slackio

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/slack-go/slack"
	"golang.org/x/time/rate"

	"github.com/turquoise-mtis/slac/internal/bot"
)

// fakeSlack は、Slack の Web API の mock。届いた要求を順に記録し、method ごとに決めた応答を返す（決めていなければ ok）。
type fakeSlack struct {
	mu       sync.Mutex
	requests []request
	replies  map[string]string // method → 応答の JSON
}

// request は、届いた要求1つ。
type request struct {
	method string
	form   map[string]any // フォームの欄。chunks は JSON の文字列で届くので、読んだもの（キーの順に左右されずに比べるため）
}

// newFakeSlack は、偽物の Web API を立て、それを呼ぶ Conn（ワークスペースは T1。chat.appendStream の間は空けない）を返す。
func newFakeSlack(t *testing.T, replies map[string]string) (*fakeSlack, *Conn) {
	t.Helper()
	f := &fakeSlack{replies: replies}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/")
		if err := r.ParseForm(); err != nil {
			t.Errorf("%s の body をフォームとして読めない: %v", method, err)
		}
		form := map[string]any{}
		for k := range r.PostForm {
			form[k] = r.PostForm.Get(k)
		}
		delete(form, "token") // トークンの送り方は slack-go が決めるので、比べない
		if s, ok := form["chunks"].(string); ok {
			var chunks any
			if err := json.Unmarshal([]byte(s), &chunks); err != nil {
				t.Errorf("%s の chunks が JSON でない: %s", method, s)
			}
			form["chunks"] = chunks
		}
		f.mu.Lock()
		f.requests = append(f.requests, request{method: method, form: form})
		f.mu.Unlock()

		res, ok := f.replies[method]
		if !ok {
			res = `{"ok":true,"ts":"9.0"}`
		}
		_, _ = io.WriteString(w, res)
	}))
	t.Cleanup(srv.Close)
	return f, &Conn{api: slack.New("xoxb-test", slack.OptionAPIURL(srv.URL+"/")), teamID: "T1", appends: rate.NewLimiter(rate.Inf, 1)}
}

// methods は、届いた要求の method を、届いた順に返す。
func (f *fakeSlack) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var got []string
	for _, r := range f.requests {
		got = append(got, r.method)
	}
	return got
}

// form は、i 番目に届いた要求のフォームの欄を返す。
func (f *fakeSlack) form(i int) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests[i].form
}

// forget は、それまでに届いた要求の記録を消す。
func (f *fakeSlack) forget() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = nil
}

// taskUpdate は、chat.startStream と chat.appendStream に送る task_update の chunk の、JSON を読んだ形。
func taskUpdate(id, title, status string) map[string]any {
	return map[string]any{"type": "task_update", "id": id, "title": title, "status": status}
}

var running = []bot.Task{{ID: "t1", Title: "Bash", Status: bot.TaskRunning}}

func TestStartStream(t *testing.T) {
	t.Run("チャンネルでは、読む人とワークスペースを渡して、タスクを出したメッセージを始める", func(t *testing.T) {
		f, c := newFakeSlack(t, nil)

		if _, err := c.StartStream(t.Context(), "C1", "1.0", "UOWNER", running); err != nil {
			t.Fatal(err)
		}

		want := map[string]any{
			"channel":           "C1",
			"thread_ts":         "1.0",
			"recipient_user_id": "UOWNER",
			"recipient_team_id": "T1",
			"chunks":            []any{taskUpdate("t1", "Bash", "in_progress")},
		}
		if diff := cmp.Diff([]string{"chat.startStream"}, f.methods()); diff != "" {
			t.Errorf("呼んだ method (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff(want, f.form(0)); diff != "" {
			t.Errorf("chat.startStream のフォーム (-want +got):\n%s", diff)
		}
	})

	t.Run("DM では、読む人を渡さない", func(t *testing.T) {
		f, c := newFakeSlack(t, nil)

		if _, err := c.StartStream(t.Context(), "D1", "1.0", "UOWNER", running); err != nil {
			t.Fatal(err)
		}

		want := map[string]any{
			"channel":   "D1",
			"thread_ts": "1.0",
			"chunks":    []any{taskUpdate("t1", "Bash", "in_progress")},
		}
		if diff := cmp.Diff(want, f.form(0)); diff != "" {
			t.Errorf("chat.startStream のフォーム (-want +got):\n%s", diff)
		}
	})

	t.Run("Slack が断ったら（ok が false）、error の欄をエラーにする", func(t *testing.T) {
		_, c := newFakeSlack(t, map[string]string{"chat.startStream": `{"ok":false,"error":"invalid_thread_ts"}`})

		_, err := c.StartStream(t.Context(), "D1", "1.0", "UOWNER", running)

		if err == nil || err.Error() != "invalid_thread_ts" {
			t.Errorf("err = %v, want invalid_thread_ts", err)
		}
	})
}

func TestStream(t *testing.T) {
	// start は、DM でメッセージ（ts は偽物が返す 9.0）を始め、その要求の記録を消す。
	start := func(t *testing.T, replies map[string]string) (*fakeSlack, bot.Stream) {
		t.Helper()
		f, c := newFakeSlack(t, replies)
		s, err := c.StartStream(t.Context(), "D1", "1.0", "UOWNER", running)
		if err != nil {
			t.Fatal(err)
		}
		f.forget()
		return f, s
	}

	t.Run("Update は、タスクの変更を chat.appendStream で送る", func(t *testing.T) {
		f, s := start(t, nil)

		if err := s.Update(t.Context(), []bot.Task{{ID: "t1", Title: "Bash", Status: bot.TaskDone}}); err != nil {
			t.Fatal(err)
		}

		if diff := cmp.Diff([]string{"chat.appendStream"}, f.methods()); diff != "" {
			t.Errorf("呼んだ method (-want +got):\n%s", diff)
		}
		want := map[string]any{"channel": "D1", "ts": "9.0", "chunks": []any{taskUpdate("t1", "Bash", "complete")}}
		if diff := cmp.Diff(want, f.form(0)); diff != "" {
			t.Errorf("chat.appendStream のフォーム (-want +got):\n%s", diff)
		}
	})

	t.Run("タスクを開いたときに足す行は、頭に印を付け、< > & をエスケープし、各行の後に改行を付けて details で送る", func(t *testing.T) {
		f, s := start(t, nil)
		task := bot.Task{ID: "others", Title: "Other tools (2)", Status: bot.TaskRunning, Details: []string{"Read: a_b.go", "Bash: Show <!channel> & more"}}

		if err := s.Update(t.Context(), []bot.Task{task}); err != nil {
			t.Fatal(err)
		}

		chunk := taskUpdate("others", "Other tools (2)", "in_progress")
		chunk["details"] = ":white_small_square: Read: a_b.go\n:white_small_square: Bash: Show &lt;!channel&gt; &amp; more\n" // details の <!channel> は通知になりうる
		want := map[string]any{"channel": "D1", "ts": "9.0", "chunks": []any{chunk}}
		if diff := cmp.Diff(want, f.form(0)); diff != "" {
			t.Errorf("chat.appendStream のフォーム (-want +got):\n%s", diff)
		}
	})

	t.Run("Finish は、タスクを反映してから回答の文を足し（文を断られてもタスクは確定させるため、分けて送る）、メッセージを止めて確定する", func(t *testing.T) {
		f, s := start(t, nil)

		if err := s.Finish(t.Context(), []bot.Task{{ID: "t1", Title: "Bash", Status: bot.TaskDone}}, "答えです"); err != nil {
			t.Fatal(err)
		}

		if diff := cmp.Diff([]string{"chat.appendStream", "chat.appendStream", "chat.stopStream"}, f.methods()); diff != "" {
			t.Fatalf("呼んだ method (-want +got):\n%s", diff)
		}
		wantTasks := map[string]any{"channel": "D1", "ts": "9.0", "chunks": []any{taskUpdate("t1", "Bash", "complete")}}
		if diff := cmp.Diff(wantTasks, f.form(0)); diff != "" {
			t.Errorf("1回目の chat.appendStream のフォーム (-want +got):\n%s", diff)
		}
		wantText := map[string]any{"channel": "D1", "ts": "9.0", "chunks": []any{map[string]any{"type": "markdown_text", "text": "答えです"}}}
		if diff := cmp.Diff(wantText, f.form(1)); diff != "" {
			t.Errorf("2回目の chat.appendStream のフォーム (-want +got):\n%s", diff)
		}
		if diff := cmp.Diff(map[string]any{"channel": "D1", "ts": "9.0"}, f.form(2)); diff != "" {
			t.Errorf("chat.stopStream のフォーム (-want +got):\n%s", diff)
		}
	})

	t.Run("Finish で反映するタスクがなければ、文だけを足す", func(t *testing.T) {
		f, s := start(t, nil)

		if err := s.Finish(t.Context(), nil, "答えです"); err != nil {
			t.Fatal(err)
		}

		if diff := cmp.Diff([]string{"chat.appendStream", "chat.stopStream"}, f.methods()); diff != "" {
			t.Errorf("呼んだ method (-want +got):\n%s", diff)
		}
	})

	t.Run("Finish で回答の文を足せなければ、メッセージを止めて確定してから、エラーを返す（書きかけで残さない）", func(t *testing.T) {
		f, s := start(t, map[string]string{"chat.appendStream": `{"ok":false,"error":"msg_too_long"}`})

		err := s.Finish(t.Context(), nil, "答えです")

		if err == nil || err.Error() != "msg_too_long" {
			t.Errorf("err = %v, want msg_too_long（呼び出し側がふつうに投稿する）", err)
		}
		if diff := cmp.Diff([]string{"chat.appendStream", "chat.stopStream"}, f.methods()); diff != "" {
			t.Errorf("呼んだ method (-want +got):\n%s", diff)
		}
	})

	t.Run("Finish でタスクを反映できなければ、文は足さず、メッセージを止めて確定してから、エラーを返す", func(t *testing.T) {
		f, s := start(t, map[string]string{"chat.appendStream": `{"ok":false,"error":"message_not_in_streaming_state"}`})

		err := s.Finish(t.Context(), []bot.Task{{ID: "t1", Title: "Bash", Status: bot.TaskDone}}, "答えです")

		if err == nil {
			t.Error("err = nil, want an error（呼び出し側がふつうに投稿する）")
		}
		if diff := cmp.Diff([]string{"chat.appendStream", "chat.stopStream"}, f.methods()); diff != "" {
			t.Errorf("呼んだ method (-want +got):\n%s", diff)
		}
	})

	t.Run("Finish で文を足せたなら、止められなくてもエラーにしない（投稿し直すと回答が2つになる）", func(t *testing.T) {
		_, s := start(t, map[string]string{"chat.stopStream": `{"ok":false,"error":"internal_error"}`})

		if err := s.Finish(t.Context(), nil, "答えです"); err != nil {
			t.Errorf("err = %v, want nil", err)
		}
	})

	t.Run("chat.appendStream は、ほかの回答のメッセージと合わせて間を空けて呼び、期限までに呼べなければ、呼ばずにエラーを返す", func(t *testing.T) {
		f, c := newFakeSlack(t, nil)
		c.appends = rate.NewLimiter(rate.Every(time.Hour), 1) // 1回呼んだら、次は1時間後まで呼べない
		s1, err := c.StartStream(t.Context(), "D1", "1.0", "UOWNER", running)
		if err != nil {
			t.Fatal(err)
		}
		s2, err := c.StartStream(t.Context(), "D2", "2.0", "UOWNER", running)
		if err != nil {
			t.Fatal(err)
		}
		f.forget()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		if err := s1.Update(ctx, running); err != nil {
			t.Fatal(err)
		}
		if err := s2.Update(ctx, running); err == nil {
			t.Error("別のメッセージの Update: err = nil, want an error（間を空けるのを1分の期限までに待てない）")
		}
		if err := s1.Finish(ctx, nil, "答えです"); err == nil {
			t.Error("Finish: err = nil, want an error（呼び出し側がふつうに投稿する）")
		}

		// Finish は、文を足せなくてもメッセージを確定する（chat.stopStream は間を空けなくてよい）
		if diff := cmp.Diff([]string{"chat.appendStream", "chat.stopStream"}, f.methods()); diff != "" {
			t.Errorf("呼んだ method (-want +got):\n%s", diff)
		}
	})
}
