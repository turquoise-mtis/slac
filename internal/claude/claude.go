// Package claude は、claude -p を1回ずつ動かし、出力の stream-json から、使ったツールと、回答と session_id を読む。Slack のことは知らない。
// os/exec で claude を起動するのは、このパッケージだけ。
package claude

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/turquoise-mtis/slac/internal/bot"
)

// Options は、claude -p の動かし方。
type Options struct {
	Timeout         time.Duration // 1回の上限。固まった claude が、そのスレッドの次の質問と、同時に動かす枠を塞ぎ続けないため
	Args            []string      // claude に足す引数。slac が付ける引数の後ろに付ける
	DisallowedTools []string      // 拒否するツール
}

// Client は、Options のとおりに claude -p を動かす。
type Client struct {
	opts     Options
	settings string // --settings で渡す slac の設定
	places   places
}

// reservedArgs は、slac が自分で付ける引数（と、会話の扱いを変える引数）。
// opts.Args で上書きすると、出力の JSON が読めなくなったり、slac の設定（Slack の送るツールの拒否など）が外れたり、会話の続きが崩れたりするので、書けないようにする。
// --fork-session は続けるたびに session ID を変え、--no-session-persistence は会話を記録しないので、どちらもスレッドの続きが切れる。
var reservedArgs = []string{
	"-p", "--print", "--output-format", "--input-format", "--disallowedTools", "--disallowed-tools", "--permission-prompts", "--settings",
	"-r", "--resume", "-c", "--continue", "--session-id", "--fork-session", "--no-session-persistence",
	"--append-system-prompt", "--append-system-prompt-file",
}

// settingsJSON は、claude に --settings で渡す slac の設定。bypass で動かさない、deny（秘密のファイル、危ないコマンド、Slack の送るツール）、サンドボックスをオンにする、の3つ。
// --settings は managed settings の次に強いので、利用者の ~/.claude や起動したディレクトリの設定では緩められない（deny は、それらの deny に足される）。
// 書いていないもの（allow、サンドボックスの allowedDomains など）は、ふだんの設定がそのまま効く。
//
//go:embed settings.json
var settingsJSON []byte

// New は、opts で claude -p を動かす Client を返す。opts.Args に reservedArgs があればエラーを返す。
func New(opts Options) (*Client, error) {
	for _, a := range opts.Args {
		if name, _, _ := strings.Cut(a, "="); slices.Contains(reservedArgs, name) {
			return nil, fmt.Errorf("claude arg %s is set by slac and cannot be overridden", name)
		}
	}
	// 1つの引数として渡すので、改行と空白を除いて1行にする（ps などで見たときも1行に収まる）
	var settings bytes.Buffer
	if err := json.Compact(&settings, settingsJSON); err != nil {
		return nil, fmt.Errorf("read settings.json: %w", err)
	}
	// claude は slac の作業ディレクトリで動く（cmd.Dir を決めない）
	dir, _ := os.Getwd()
	home, _ := os.UserHomeDir()
	return &Client{opts: opts, settings: settings.String(), places: places{dir: dir, home: home}}, nil
}

// noSession は、--resume に渡した ID の会話がないときに、claude が stderr に出す文。
const noSession = "No conversation found with session ID"

// Ask は、起動したディレクトリで claude -p を動かし、q の回答を返す。
// q.Resume なら q.SessionID の会話の続きとして聞き、その会話がなければ（claude が古い記録を消した、slac が始めていないスレッドなど）q.SessionID で新しく始める。
// q.OnTool には、claude がツールを使い始めたときと使い終わったときに、出力を読みながら知らせる。
// エラーは、claude の失敗なら result か stderr の文、時間切れなら context.DeadlineExceeded。
func (c *Client) Ask(ctx context.Context, q bot.Question) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.opts.Timeout)
	defer cancel()

	if q.OnTool == nil {
		q.OnTool = func(bot.ToolEvent) {}
	}

	reply, err := c.run(ctx, q)
	if q.Resume && err != nil && strings.Contains(err.Error(), noSession) {
		slog.Info("前の会話が見つからないので、新しい session で始めます", "session_id", q.SessionID)
		q.Resume = false
		reply, err = c.run(ctx, q)
	}
	// 時間切れで止めると、claude は is_error の JSON を出すか、何も出さずに終わり、err になる。err が nil なら、期限を過ぎていても回答を使う。
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", ctx.Err()
	}
	return reply, err
}

// run は、claude -p を1回動かし、回答を返す。q.Resume なら --resume で q.SessionID の続きを、でなければ --session-id で q.SessionID を始める。
func (c *Client) run(ctx context.Context, q bot.Question) (string, error) {
	// 権限は、ふだんの Claude Code の設定に、slac の設定（settings.json）を重ねたものに従う。確認が要る操作は、答える人がいないので待たずに断る。
	// Slack の送るツールは settings.json の deny で拒否する。コネクタは本人として投稿するので、照合を通って Bot がまた答え、ループになりうる。
	// 途中で使ったツールを知るため、出力は stream-json にする（-p では --verbose が要る）。
	args := []string{
		"-p",
		"--output-format", "stream-json", "--verbose",
		"--permission-prompts", "none",
		"--settings", c.settings,
	}
	if len(c.opts.DisallowedTools) > 0 {
		args = append(args, "--disallowedTools", strings.Join(c.opts.DisallowedTools, ","))
	}
	if q.SystemPrompt != "" {
		args = append(args, "--append-system-prompt", q.SystemPrompt)
	}
	args = append(args, c.opts.Args...)
	if q.Resume {
		args = append(args, "--resume", q.SessionID)
	} else {
		args = append(args, "--session-id", q.SessionID)
	}

	cmd := exec.CommandContext(ctx, "claude", args...)
	// 止めるときは SIGKILL ではなく SIGINT を送る。SIGKILL だと claude だけが死に、claude が Bash で動かしていたコマンドが残る。
	// SIGINT なら claude が子を片付けてから終わる（止めるまでの会話は記録に残る）。止まらなければ WaitDelay の後に Go が SIGKILL を送る。
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.Stdin = strings.NewReader(q.Text) // argv に入れると「-」で始まる質問がフラグに読まれる
	// claude が起動したプロセスがパイプを握ったままだと、claude を止めても Wait が戻らず、そのスレッドの次の質問が始まらない（slac を止めるときも終われない）。
	// WaitDelay が効くように、stdout は *os.File でなく io.Pipe で受ける（Wait が、期限を過ぎたパイプを閉じてくれる）。
	cmd.WaitDelay = 10 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("run claude -p: %w", err)
	}

	waited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = pw.Close() // 読む側に終わりを知らせる(EOF)
		waited <- err
	}()

	res, readErr := readStream(pr, q.OnTool, c.places)
	_, _ = io.Copy(io.Discard, pr) // 読むのをやめた残りを捨てる。読まないと claude の出力が詰まり、Wait が戻らない
	runErr := <-waited

	reply, got, err := answer(res, readErr, stderr.String(), runErr)
	if got != "" && got != q.SessionID {
		// claude が続きを別の ID で記録すると（--fork-session のように）、次の返信は、この回の会話を知らない古い会話を続けてしまう。
		slog.Warn("claude が、渡したのと別の session ID を返しました。このスレッドの続きは、この回の会話を引き継ぎません", "want", q.SessionID, "got", got)
	}
	return reply, err
}
