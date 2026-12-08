package slackio

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
	"github.com/turquoise-mtis/slac/internal/bot"
)

// receiver は、goroutine で動かした receive と、receive が handle に渡した Message の Text の記録。
type receiver struct {
	events chan<- socketmode.Event // Slack から届いたイベントの代わりに入れる（receive が読む Events）
	cancel context.CancelFunc      // receive に渡した ctx を切る
	done   chan struct{}           // receive が戻ったら閉じる

	mu    sync.Mutex
	texts []string
}

// startReceive は、receive を goroutine で動かす。handle は、渡された Message の Text を記録し、
// release が nil でなければ、release が閉じるまで戻らない。receive は、ケースの終わりに ctx を切って止める。
func startReceive(t *testing.T, release <-chan struct{}) *receiver {
	t.Helper()
	c := &Conn{sm: socketmode.New(slack.New("xoxb-test"))}
	ctx, cancel := context.WithCancel(t.Context())
	r := &receiver{events: c.sm.Events, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		c.receive(ctx, func(ctx context.Context, m bot.Message) {
			r.mu.Lock()
			r.texts = append(r.texts, m.Text)
			r.mu.Unlock()
			if release != nil {
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-r.done
	})
	return r
}

// handled は、ここまでに handle に渡された Message の Text を、渡された順に返す。
func (r *receiver) handled() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.texts)
}

func TestReceive(t *testing.T) {
	t.Run("DM とメンションを、届いた順に1件ずつ handle に渡す（handle が戻るまで、次を渡さない）", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			r := startReceive(t, release)

			r.events <- socketEvent(t, `{"type":"message","channel_type":"im","channel":"D1","user":"UOWNER","text":"1つ目","ts":"1.0"}`)
			r.events <- socketEvent(t, `{"type":"app_mention","channel":"C1","user":"UOWNER","text":"<@UBOT> 2つ目","ts":"2.0"}`)
			synctest.Wait()
			before := r.handled()
			close(release)
			synctest.Wait()

			if diff := cmp.Diff([]string{"1つ目"}, before); diff != "" {
				t.Errorf("1つ目の handle が戻る前に渡した Text (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff([]string{"1つ目", "<@UBOT> 2つ目"}, r.handled()); diff != "" {
				t.Errorf("handle に渡した Text (-want +got):\n%s", diff)
			}
		})
	})

	t.Run("同じ投稿（channel と ts が同じ）がもう一度届いても、handle には1回だけ渡す", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := startReceive(t, nil)
			question := socketEvent(t, `{"type":"message","channel_type":"im","channel":"D1","user":"UOWNER","text":"質問","ts":"1.0"}`)

			r.events <- question
			r.events <- question // Slack が送り直した
			r.events <- socketEvent(t, `{"type":"message","channel_type":"im","channel":"D2","user":"UOWNER","text":"別のチャンネルの質問","ts":"1.0"}`)
			synctest.Wait()

			if diff := cmp.Diff([]string{"質問", "別のチャンネルの質問"}, r.handled()); diff != "" {
				t.Errorf("handle に渡した Text (-want +got):\n%s", diff)
			}
		})
	})

	t.Run("DM とメンション以外のイベントは、handle に渡さない", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := startReceive(t, nil)

			r.events <- socketmode.Event{Type: socketmode.EventTypeConnectionError,
				Data: &slack.ConnectionErrorEvent{Attempt: 1, ErrorObj: errors.New("invalid_auth")}}
			r.events <- socketmode.Event{Type: socketmode.EventTypeHello, Request: &socketmode.Request{Type: "hello"}}
			r.events <- socketEvent(t, `{"type":"reaction_added","user":"UOWNER","reaction":"eyes","item":{"type":"message","channel":"D1","ts":"1.0"}}`)
			synctest.Wait()

			if got := r.handled(); len(got) != 0 {
				t.Errorf("handle に渡した Text = %q, want なし", got)
			}
		})
	})

	t.Run("ctx が切れたら戻り、その後に届いたイベントは handle に渡さない", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := startReceive(t, nil)

			r.cancel()
			synctest.Wait()
			r.events <- socketEvent(t, `{"type":"message","channel_type":"im","channel":"D1","user":"UOWNER","text":"質問","ts":"1.0"}`)
			synctest.Wait()

			select {
			case <-r.done:
			default:
				t.Error("ctx が切れても、receive が戻らない")
			}
			if got := r.handled(); len(got) != 0 {
				t.Errorf("handle に渡した Text = %q, want なし", got)
			}
		})
	})
}

// socketEvent は、Slack の実物の形のイベント（events_api の event の中身）を、socketmode が Events に入れるのと同じ形にする。
func socketEvent(t *testing.T, event string) socketmode.Event {
	t.Helper()
	ev, err := slackevents.ParseEvent(json.RawMessage(`{"type":"event_callback","event":`+event+`}`), slackevents.OptionNoVerifyToken())
	if err != nil {
		t.Fatal(err)
	}
	return socketmode.Event{Type: socketmode.EventTypeEventsAPI, Data: ev, Request: &socketmode.Request{Type: "events_api", EnvelopeID: "E1"}}
}

// limitedSlack は、Slack の Web API の偽物。最初の limited 回は 429（Retry-After は retryAfter）を返し、その後は ok を返す。
// 届いた要求の本文を、届いた順に記録する。
type limitedSlack struct {
	mu     sync.Mutex
	bodies []string
}

// newLimitedSlack は、limitedSlack を立て、それを retryTransport で呼ぶ Conn を返す。timeout は http.Client の期限（0 なら期限なし）。
func newLimitedSlack(t *testing.T, limited int, retryAfter string, timeout time.Duration) (*limitedSlack, *Conn) {
	t.Helper()
	f := &limitedSlack{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("body を読めない: %v", err)
		}
		f.mu.Lock()
		f.bodies = append(f.bodies, string(b))
		n := len(f.bodies)
		f.mu.Unlock()

		if n <= limited {
			w.Header().Set("Retry-After", retryAfter)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"ok":false,"error":"ratelimited"}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"ts":"9.0"}`)
	}))
	t.Cleanup(srv.Close)
	client := &http.Client{Timeout: timeout, Transport: retryTransport{base: http.DefaultTransport}}
	return f, &Conn{api: slack.New("xoxb-test", slack.OptionAPIURL(srv.URL+"/"), slack.OptionHTTPClient(client))}
}

// requests は、届いた要求の本文を、届いた順に返す。
func (f *limitedSlack) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.bodies)
}

func TestRetryTransport(t *testing.T) {
	t.Run("Slack が 429 を返したら、Retry-After の秒数だけ待って、同じ要求を1回だけ送り直す", func(t *testing.T) {
		f, c := newLimitedSlack(t, 1, "1", 30*time.Second)

		start := time.Now()
		err := c.Post(t.Context(), "D1", "1.0", "答えです")
		elapsed := time.Since(start)

		if err != nil {
			t.Fatalf("err = %v, want nil", err)
		}
		got := f.requests()
		if len(got) != 2 || got[0] != got[1] {
			t.Errorf("届いた要求 = %q, want 同じ本文が2回", got)
		}
		if elapsed < time.Second {
			t.Errorf("送り直すまで %v, want 1s 以上（Retry-After の秒数）", elapsed)
		}
	})

	t.Run("送り直しても 429 なら、もう送り直さず、429 のエラーを返す", func(t *testing.T) {
		f, c := newLimitedSlack(t, 2, "0", 30*time.Second)

		err := c.Post(t.Context(), "D1", "1.0", "答えです")

		if _, ok := errors.AsType[*slack.RateLimitedError](err); !ok {
			t.Errorf("err = %v, want *slack.RateLimitedError", err)
		}
		if n := len(f.requests()); n != 2 {
			t.Errorf("届いた要求の数 = %d, want 2", n)
		}
	})

	t.Run("待つと http.Client の期限を過ぎるなら、待たず、送り直さず、429 のエラーを返す", func(t *testing.T) {
		f, c := newLimitedSlack(t, 1, "60", 30*time.Second)

		err := c.Post(t.Context(), "D1", "1.0", "答えです")

		// 待っていたら、30秒後に期限切れのエラーになる
		if _, ok := errors.AsType[*slack.RateLimitedError](err); !ok {
			t.Errorf("err = %v, want *slack.RateLimitedError", err)
		}
		if n := len(f.requests()); n != 1 {
			t.Errorf("届いた要求の数 = %d, want 1", n)
		}
	})

	t.Run("待っている間に ctx が切れたら、送り直さず、ctx のエラーを返す", func(t *testing.T) {
		f, c := newLimitedSlack(t, 1, "60", 0)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(100*time.Millisecond, cancel)

		start := time.Now()
		err := c.Post(ctx, "D1", "1.0", "答えです")
		elapsed := time.Since(start)

		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
		if elapsed > 30*time.Second {
			t.Errorf("戻るまで %v, want ctx が切れたらすぐ（Retry-After の60秒を待たない）", elapsed)
		}
		if n := len(f.requests()); n != 1 {
			t.Errorf("届いた要求の数 = %d, want 1", n)
		}
	})

	t.Run("429 に Retry-After の秒数がなければ、送り直さず、エラーを返す", func(t *testing.T) {
		f, c := newLimitedSlack(t, 1, "", 30*time.Second)

		err := c.Post(t.Context(), "D1", "1.0", "答えです")

		if err == nil {
			t.Error("err = nil, want an error")
		}
		if n := len(f.requests()); n != 1 {
			t.Errorf("届いた要求の数 = %d, want 1", n)
		}
	})
}

// TestToMessage は、Slack のイベントから、bot に渡す Message への変換を確かめる。
// 答えるかどうかは bot が決めるので、ここでは、答えない投稿を bot が見分けられる形（User が空、Edited など）になることを確かめる。
func TestToMessage(t *testing.T) {
	for _, tt := range []struct {
		name  string
		event string
		want  bot.Message
	}{
		{
			name:  "DM",
			event: `{"type":"message","channel_type":"im","channel":"D1","user":"UOWNER","text":"質問","ts":"2.0"}`,
			want:  bot.Message{Channel: "D1", TS: "2.0", User: "UOWNER", Text: "質問"},
		},
		{
			name:  "スレッドの中の DM",
			event: `{"type":"message","channel_type":"im","channel":"D1","user":"UOWNER","text":"続き","ts":"2.0","thread_ts":"1.0"}`,
			want:  bot.Message{Channel: "D1", TS: "2.0", ThreadTS: "1.0", User: "UOWNER", Text: "続き"},
		},
		{
			name:  "メンション",
			event: `{"type":"app_mention","channel":"C1","user":"UOWNER","text":"<@UBOT> 質問","ts":"2.0"}`,
			want:  bot.Message{Channel: "C1", TS: "2.0", User: "UOWNER", Text: "<@UBOT> 質問"},
		},
		{
			name:  "スレッドの中のメンション",
			event: `{"type":"app_mention","channel":"C1","user":"UOWNER","text":"<@UBOT> 続き","ts":"2.0","thread_ts":"1.0"}`,
			want:  bot.Message{Channel: "C1", TS: "2.0", ThreadTS: "1.0", User: "UOWNER", Text: "<@UBOT> 続き"},
		},
		{
			name:  "編集したメンション（Edited を立てる）",
			event: `{"type":"app_mention","channel":"C1","user":"UOWNER","text":"<@UBOT> 質問","ts":"1.0","edited":{"user":"UOWNER","ts":"3.0"}}`,
			want:  bot.Message{Channel: "C1", TS: "1.0", User: "UOWNER", Text: "<@UBOT> 質問", Edited: true},
		},
		{
			name:  "Bot 自身の回答（User は Bot になる）",
			event: `{"type":"message","channel_type":"im","channel":"D1","user":"UBOT","bot_id":"B1","text":"回答","ts":"2.0","thread_ts":"1.0"}`,
			want:  bot.Message{Channel: "D1", TS: "2.0", ThreadTS: "1.0", User: "UBOT", Text: "回答"},
		},
		{
			// 中の message の user は本人だが、それを使うと、編集やリンクの展開のたびにまた答えてしまう
			name:  "DM の編集の通知（User を空にする）",
			event: `{"type":"message","subtype":"message_changed","channel_type":"im","channel":"D1","ts":"3.0","message":{"type":"message","user":"UOWNER","text":"直した","ts":"1.0","edited":{"user":"UOWNER","ts":"3.0"}}}`,
			want:  bot.Message{Channel: "D1", TS: "3.0"},
		},
		{
			name:  "DM の削除の通知（User を空にする）",
			event: `{"type":"message","subtype":"message_deleted","channel_type":"im","channel":"D1","ts":"4.0","deleted_ts":"1.0","previous_message":{"type":"message","user":"UOWNER","text":"質問","ts":"1.0"}}`,
			want:  bot.Message{Channel: "D1", TS: "4.0"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := toMessage(innerEvent(t, tt.event))

			if !ok {
				t.Fatal("ok = false, want true")
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Message (-want +got):\n%s", diff)
			}
		})
	}

	t.Run("DM とメンション以外のイベントは受け取らない", func(t *testing.T) {
		_, ok := toMessage(innerEvent(t, `{"type":"reaction_added","user":"UOWNER","reaction":"eyes","item":{"type":"message","channel":"D1","ts":"1.0"}}`))

		if ok {
			t.Error("ok = true, want false")
		}
	})
}

// innerEvent は、Slack の実物の形のイベント（events_api の event の中身）を、socketmode と同じ ParseEvent で読む。
func innerEvent(t *testing.T, event string) any {
	t.Helper()
	ev, err := slackevents.ParseEvent(json.RawMessage(`{"type":"event_callback","event":`+event+`}`), slackevents.OptionNoVerifyToken())
	if err != nil {
		t.Fatal(err)
	}
	return ev.InnerEvent.Data
}
