package slackio

import (
	"context"
	"log/slog"
	"strings"

	"github.com/slack-go/slack"
	"golang.org/x/time/rate"

	"github.com/turquoise-mtis/slac/internal/bot"
)

// stream は、chat.startStream で始めた回答のメッセージ。
type stream struct {
	api         *slack.Client
	appends     *rate.Limiter // Conn の appends（ほかの回答のメッセージと共有する）
	channel, ts string
}

// StartStream は、chat.startStream で、channel の threadTS のスレッドに、tasks を出した回答のメッセージを始める。
// チャンネルでは、読む人として recipient とワークスペースの ID を渡す（DM では要らない）。
func (c *Conn) StartStream(ctx context.Context, channel, threadTS, recipient string, tasks []bot.Task) (bot.Stream, error) {
	opts := []slack.MsgOption{slack.MsgOptionTS(threadTS), slack.MsgOptionChunks(taskChunks(tasks)...)}
	if !strings.HasPrefix(channel, "D") {
		opts = append(opts, slack.MsgOptionRecipientUserID(recipient), slack.MsgOptionRecipientTeamID(c.teamID))
	}
	_, ts, err := c.api.StartStreamContext(ctx, channel, opts...)
	if err != nil {
		return nil, err
	}
	return &stream{api: c.api, appends: c.appends, channel: channel, ts: ts}, nil
}

// Update は、chat.appendStream で、タスクを足すか、タスクの状態を変える。
func (s *stream) Update(ctx context.Context, tasks []bot.Task) error {
	return s.appendChunks(ctx, taskChunks(tasks)...)
}

// Finish は、chat.appendStream で tasks を反映してから回答の文を足し、chat.stopStream でメッセージを確定する。
// タスクと文は分けて送る。文を断られてもタスクの状態は確定させるため（タスクが多いと、短い文でも msg_too_long になる）。
// 文を足せなかったら、メッセージを確定してからエラーを返す（回答は呼び出し側がふつうに投稿する。書きかけのまま10分残さない）。
func (s *stream) Finish(ctx context.Context, tasks []bot.Task, text string) error {
	if len(tasks) > 0 {
		if err := s.appendChunks(ctx, taskChunks(tasks)...); err != nil {
			s.stop(ctx)
			return err
		}
	}
	if err := s.appendChunks(ctx, slack.NewMarkdownTextChunk(truncate(text, maxTextRunes))); err != nil {
		s.stop(ctx)
		return err
	}
	s.stop(ctx)
	return nil
}

// appendChunks は、ほかの回答のメッセージと合わせて appendInterval の間を空けてから、chat.appendStream で chunks を書き足す。
// 間を空けるのを待つ間に ctx が切れたら（期限までに呼べないと分かったときも）、呼ばずにエラーを返す。
func (s *stream) appendChunks(ctx context.Context, chunks ...slack.StreamChunk) error {
	if err := s.appends.Wait(ctx); err != nil {
		return err
	}
	_, _, err := s.api.AppendStreamContext(ctx, s.channel, s.ts, slack.MsgOptionChunks(chunks...))
	return err
}

// stop は、chat.stopStream でメッセージを確定する。失敗はログに残すだけにする（Slack が10分で確定する）。
func (s *stream) stop(ctx context.Context) {
	if _, _, err := s.api.StopStreamContext(ctx, s.channel, s.ts); err != nil {
		slog.Warn("回答のメッセージを確定できませんでした", "channel", s.channel, "ts", s.ts, "err", err)
	}
}

// taskChunks は、tasks を、Slack に送る task_update の chunk にする（Task の状態の値は、Slack の値と同じ）。
// details は送った分が後ろに足されていくので、Task の Details（新しく足す行）だけを送る。
func taskChunks(tasks []bot.Task) []slack.StreamChunk {
	chunks := make([]slack.StreamChunk, 0, len(tasks))
	for _, t := range tasks {
		chunks = append(chunks, slack.TaskUpdateChunk{
			Type: slack.StreamChunkTaskUpdate, ID: t.ID, Title: t.Title, Status: slack.TaskCardStatus(t.Status),
			Details: detailsText(t.Details),
		})
	}
	return chunks
}

// detailsEscaper は、details の文の < > & を、Slack の書き方でエスケープする。
// details は markdown として整形され、<https://…|…> がリンクになる（本物で確かめた）。<!channel> のような通知を効かせないため。
var detailsEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// detailsMark は、details の各行の頭に付ける印。
const detailsMark = ":white_small_square: "

// detailsText は、タスクを開いたときに新しく足す行 lines を、task_update の details の文にする。
// Slack は details を置き換えずに後ろに足すので、1行ずつ完結する書き方にし、各行の後に改行を付ける。
func detailsText(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(detailsMark)
		b.WriteString(detailsEscaper.Replace(l))
		b.WriteString("\n")
	}
	return b.String()
}
