package slackio

import (
	"context"

	"github.com/slack-go/slack"
)

// maxTextRunes は、投稿する文の上限。markdown_text は12,000字までだが、数え方を確かめていないので余裕を見る。
// UTF-16 で数えるなら絵文字の多い文は超えうるが、そのときは Post がエラーを返す。
const maxTextRunes = 11000

// React は、channel の ts の投稿にリアクション name を付ける。
func (c *Conn) React(ctx context.Context, channel, ts, name string) error {
	return c.api.AddReactionContext(ctx, name, slack.NewRefToMessage(channel, ts))
}

// Unreact は、channel の ts の投稿から、Bot が付けたリアクション name を外す。
func (c *Conn) Unreact(ctx context.Context, channel, ts, name string) error {
	return c.api.RemoveReactionContext(ctx, name, slack.NewRefToMessage(channel, ts))
}

// SetStatus は、assistant.threads.setStatus で、channel の threadTS のスレッドに作業中の印を出す。status が空なら消す。
func (c *Conn) SetStatus(ctx context.Context, channel, threadTS, status string) error {
	return c.api.SetAssistantThreadsStatusContext(ctx, slack.AssistantThreadsSetStatusParameters{
		ChannelID: channel, ThreadTS: threadTS, Status: status,
	})
}

// Post は、text を markdown_text で channel の threadTS のスレッドに投稿する。
// 上限を超える text は切り、切ったことを末尾に書く。
func (c *Conn) Post(ctx context.Context, channel, threadTS, text string) error {
	_, _, err := c.api.PostMessageContext(ctx, channel,
		slack.MsgOptionTS(threadTS), slack.MsgOptionMarkdownText(truncate(text, maxTextRunes)))
	return err
}

// cutNote は、切った文の末尾に足す断り書き。
const cutNote = "\n\n(truncated because it was too long)"

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + cutNote
	}
	return s
}
