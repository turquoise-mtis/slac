package slackio

import (
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/slack-go/slack/slackevents"

	"github.com/turquoise-mtis/slac/internal/bot"
)

// innerEvent は、Slack の実物の形のイベント（events_api の event の中身）を、socketmode と同じ ParseEvent で読む。
func innerEvent(t *testing.T, event string) any {
	t.Helper()
	ev, err := slackevents.ParseEvent(json.RawMessage(`{"type":"event_callback","event":`+event+`}`), slackevents.OptionNoVerifyToken())
	if err != nil {
		t.Fatal(err)
	}
	return ev.InnerEvent.Data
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
