// slac は、Slack の DM かメンションを受けて手元の claude -p に答えさせ、回答をスレッドに返す1人用の Bot。
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/turquoise-mtis/slac/internal/bot"
	"github.com/turquoise-mtis/slac/internal/claude"
	"github.com/turquoise-mtis/slac/internal/config"
	"github.com/turquoise-mtis/slac/internal/slackio"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// ctx が切れたらすぐシグナルの扱いを既定に戻す。Slack の接続を閉じるのや、答えている途中の質問の片付けが固まっても、2回目の Ctrl+C で終われる。
	context.AfterFunc(ctx, stop)

	cfg, err := config.Load(ctx)
	if err != nil {
		exit("設定を読めませんでした。.env を確かめてください", "err", err)
	}

	// claude に引き継ぐ前に消す。
	// - ANTHROPIC_*：あると claude -p はサブスクではなく従量課金で動く。
	// - SLACK_*_TOKEN：claude が起動するフックからも読めてしまうのを防ぐ。
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "SLACK_APP_TOKEN", "SLACK_BOT_TOKEN"} {
		_ = os.Unsetenv(k)
	}

	conn := slackio.New(cfg.SlackAppToken, cfg.SlackBotToken)
	botID, err := conn.AuthTest(ctx)
	if err != nil {
		// トークンの誤りは直すまで同じなので起動し直さない。ネットワークの失敗（起動直後でまだつながっていないなど）は起動し直す。
		if slackio.IsRejected(err) {
			exit("auth.test に失敗しました。SLACK_BOT_TOKEN を確かめてください", "err", err)
		}
		exitToRetry("auth.test に失敗しました。ネットワークを確かめてください。起動し直します", "err", err)
	}
	if botID == cfg.OwnerID {
		exit("SLACK_OWNER_ID が Bot 自身の ID です。自分のメンバー ID を設定してください", "owner_id", cfg.OwnerID)
	}

	asker, err := claude.New(claude.Options{
		Timeout:         cfg.Claude.Timeout,
		Args:            cfg.Claude.Args,
		DisallowedTools: cfg.Claude.DisallowedTools,
	})
	if err != nil {
		exit("SLAC_CLAUDE_ARGS を確かめてください", "err", err)
	}

	b := bot.New(bot.Config{
		Owner: cfg.OwnerID, BotID: botID, Timeout: cfg.Claude.Timeout, Reaction: cfg.Reaction, MaxConcurrency: cfg.MaxConcurrency,
	}, conn, asker)
	slog.Info("起動しました", "bot_user_id", botID, "owner_id", cfg.OwnerID, "reaction", cfg.Reaction, "max_concurrency", cfg.MaxConcurrency,
		"claude_timeout", cfg.Claude.Timeout, "claude_args", cfg.Claude.Args, "disallowed_tools", cfg.Claude.DisallowedTools)

	err = conn.Run(ctx, b.Handle)
	if ctx.Err() == nil {
		// Run が自分から戻るのは、トークンが無効など、張り直しても無駄なときだけ。
		exit("Slack に接続できませんでした。SLACK_APP_TOKEN を確かめてください", "err", err)
	}
	// ctx が切れたので、動いている claude には SIGINT が届いている。claude が終わり、止めたことをスレッドに書き終えるまで待つ。
	// 待たずに終わると、書きかけの回答のメッセージが残り、launchd が片付けの途中の claude を止めてしまう。
	slog.Info("止めています。答えている途中の質問を片付けます（もう一度 Ctrl+C を押すと、待たずに終わります）")
	b.Wait()
	slog.Info("止めました")
}

// exit は、msg をログに出し、終了コード0で終わる。設定の誤りなど、直すまで同じ失敗になるときに使う（launchd は起動し直さない）。
func exit(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(0)
}

// exitToRetry は、msg をログに出し、終了コード1で終わる。ネットワークの失敗など、時間をおけば直りうるときに使う（launchd が起動し直す）。
func exitToRetry(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(1)
}
