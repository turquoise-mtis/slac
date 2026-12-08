package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/turquoise-mtis/slac/internal/bot"
)

// fakeScript は、PATH の先頭に置く偽の claude。呼ばれるたびに、引数（1行に1つ）と区切りの行を calls に足し、stdin を stdin に書く。
// FAKE_NO_SESSION があれば、--resume には本物と同じ文で「会話がない」と答える。
// FAKE_SLEEP があればその秒数だけ待ってから、FAKE_STDOUT と FAKE_STDERR を出し、FAKE_EXIT で終わる。
// 本物と同じく、SIGINT を受けたら子（sleep）を片付け、FAKE_ON_INTERRUPT（本物は is_error の JSON）を出して終わる。
const fakeScript = `#!/bin/sh
trap 'kill $pid 2>/dev/null; echo INT > "$FAKE_DIR/signal"; printf "%s" "$FAKE_ON_INTERRUPT"; exit 0' INT
printf '%s\n' "$@" '<end>' >> "$FAKE_DIR/calls"
cat > "$FAKE_DIR/stdin"
case " $* " in *" --resume "*)
	if [ -n "$FAKE_NO_SESSION" ]; then
		echo "No conversation found with session ID: $FAKE_NO_SESSION" >&2
		exit 1
	fi
esac
if [ -n "$FAKE_SLEEP" ]; then
	sleep "$FAKE_SLEEP" >/dev/null 2>&1 &
	pid=$!
	wait $pid
fi
printf '%s' "$FAKE_STDOUT"
printf '%s' "$FAKE_STDERR" >&2
exit "$FAKE_EXIT"
`

// fakeClaude は、偽の claude の動き方。
type fakeClaude struct {
	stdout, stderr string
	exit           int
	sleep          time.Duration // 出す前に待つ時間（秒に切り捨てる）
	onInterrupt    string        // SIGINT を受けたときに stdout に出す文
	noSession      string        // 空でなければ、--resume にはこの ID の会話がないと答える
}

// install は、偽の claude を一時ディレクトリに置いて PATH の先頭に足し、呼ばれたときの記録を返す。
func (f fakeClaude) install(t *testing.T) record {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_DIR", dir)
	t.Setenv("FAKE_STDOUT", f.stdout)
	t.Setenv("FAKE_STDERR", f.stderr)
	t.Setenv("FAKE_EXIT", strconv.Itoa(f.exit))
	t.Setenv("FAKE_ON_INTERRUPT", f.onInterrupt)
	t.Setenv("FAKE_NO_SESSION", f.noSession)
	sleep := ""
	if f.sleep > 0 {
		sleep = strconv.Itoa(int(f.sleep.Seconds()))
	}
	t.Setenv("FAKE_SLEEP", sleep)
	return record{dir}
}

// record は、偽の claude が呼ばれたときの記録。
type record struct{ dir string }

// calls は、呼ばれるたびの引数を、呼ばれた順に返す。
func (r record) calls(t *testing.T) [][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	var args []string
	for line := range strings.Lines(string(b)) {
		if line = strings.TrimSuffix(line, "\n"); line == "<end>" {
			calls = append(calls, args)
			args = nil
		} else {
			args = append(args, line)
		}
	}
	return calls
}

// stdin は、最後に呼ばれたときに stdin で受け取った文を返す。
func (r record) stdin(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, "stdin"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// interrupted は、SIGINT を受けたかを返す。
func (r record) interrupted() bool {
	_, err := os.Stat(filepath.Join(r.dir, "signal"))
	return err == nil
}

// settingsArg は、--settings に渡るはずの値。埋め込んだ settings.json を1行にしたもの。
var settingsArg = func() string {
	var b bytes.Buffer
	if err := json.Compact(&b, settingsJSON); err != nil {
		panic(err)
	}
	return b.String()
}()

// baseArgs は、質問ごとに必ず付く引数。出力は stream-json で、確認を待たず、slac の設定を渡す。
var baseArgs = []string{
	"-p",
	"--output-format", "stream-json", "--verbose",
	"--permission-prompts", "none",
	"--settings", settingsArg,
}

// okJSON は、本物の result のイベントから要らない欄を除いたもの。形が変わっていないかは、次で本物を見て比べる：
//
//	echo こんにちは | claude -p --output-format stream-json --verbose --tools Read
const okJSON = `{"type":"result","subtype":"success","is_error":false,"result":"答えです","session_id":"s-1"}`

// newClient は、opts で Client を作る。作れなければテストを止める。
func newClient(t *testing.T, opts Options) *Client {
	t.Helper()
	c, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAsk(t *testing.T) {
	t.Run("新しい会話は、決めた session ID で始め、質問は stdin で渡す", func(t *testing.T) {
		rec := fakeClaude{stdout: okJSON}.install(t)

		reply, err := newClient(t, Options{Timeout: time.Minute}).Ask(t.Context(), bot.Question{Text: "-で始まる質問", SessionID: "s-1"})

		if reply != "答えです" || err != nil {
			t.Errorf("Ask = (%q, %v), want (答えです, nil)", reply, err)
		}
		if diff := cmp.Diff([][]string{slices.Concat(baseArgs, []string{"--session-id", "s-1"})}, rec.calls(t)); diff != "" {
			t.Errorf("引数 (-want +got):\n%s", diff)
		}
		// 「-」で始まる質問を引数に入れると、フラグに読まれる
		if got := rec.stdin(t); got != "-で始まる質問" {
			t.Errorf("stdin = %q, want 質問", got)
		}
	})

	t.Run("続きなら、--resume で session ID の会話を続ける", func(t *testing.T) {
		rec := fakeClaude{stdout: okJSON}.install(t)

		if _, err := newClient(t, Options{Timeout: time.Minute}).Ask(t.Context(), bot.Question{Text: "続き", SessionID: "s-1", Resume: true}); err != nil {
			t.Fatal(err)
		}

		if diff := cmp.Diff([][]string{slices.Concat(baseArgs, []string{"--resume", "s-1"})}, rec.calls(t)); diff != "" {
			t.Errorf("引数 (-want +got):\n%s", diff)
		}
	})

	t.Run("拒否するツールを書いたときだけ --disallowedTools を付け、システムプロンプトと設定の引数を、slac の引数の後ろに付ける", func(t *testing.T) {
		rec := fakeClaude{stdout: okJSON}.install(t)
		opts := Options{Timeout: time.Minute, Args: []string{"--model", "opus"}, DisallowedTools: []string{"Bash"}}

		if _, err := newClient(t, opts).Ask(t.Context(), bot.Question{Text: "質問", SessionID: "s-1", SystemPrompt: "Slack で答える"}); err != nil {
			t.Fatal(err)
		}

		want := []string{
			"-p",
			"--output-format", "stream-json", "--verbose",
			"--permission-prompts", "none",
			"--settings", settingsArg,
			"--disallowedTools", "Bash",
			"--append-system-prompt", "Slack で答える",
			"--model", "opus",
			"--session-id", "s-1",
		}
		if diff := cmp.Diff([][]string{want}, rec.calls(t)); diff != "" {
			t.Errorf("引数 (-want +got):\n%s", diff)
		}
	})

	t.Run("使ったツールを、出力を読みながら OnTool に知らせる", func(t *testing.T) {
		fakeClaude{stdout: toolsJSON}.install(t)
		var got []bot.ToolEvent

		_, err := newClient(t, Options{Timeout: time.Minute}).Ask(t.Context(), bot.Question{
			Text: "質問", SessionID: "s-1", OnTool: func(ev bot.ToolEvent) { got = append(got, ev) },
		})

		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 4 {
			t.Errorf("知らせた数 = %d, want 4（2つのツールの始めと終わり）: %+v", len(got), got)
		}
	})

	t.Run("続きの会話が見つからなければ、同じ session ID で新しく始め直す", func(t *testing.T) {
		rec := fakeClaude{stdout: okJSON, noSession: "s-1"}.install(t)

		reply, err := newClient(t, Options{Timeout: time.Minute}).Ask(t.Context(), bot.Question{Text: "続き", SessionID: "s-1", Resume: true})

		if reply != "答えです" || err != nil {
			t.Errorf("Ask = (%q, %v), want (答えです, nil)", reply, err)
		}
		want := [][]string{
			slices.Concat(baseArgs, []string{"--resume", "s-1"}),
			slices.Concat(baseArgs, []string{"--session-id", "s-1"}),
		}
		if diff := cmp.Diff(want, rec.calls(t)); diff != "" {
			t.Errorf("呼び出しの引数 (-want +got):\n%s", diff)
		}
	})

	t.Run("JSON を出さずに失敗したら、stderr の文をエラーにする", func(t *testing.T) {
		fakeClaude{stderr: "Error: not logged in\n", exit: 1}.install(t)

		_, err := newClient(t, Options{Timeout: time.Minute}).Ask(t.Context(), bot.Question{Text: "質問", SessionID: "s-1"})

		if err == nil || err.Error() != "Error: not logged in" {
			t.Errorf("err = %v, want Error: not logged in", err)
		}
	})

	t.Run("上限を過ぎたら、SIGKILL ではなく SIGINT で止めて、DeadlineExceeded を返す", func(t *testing.T) {
		// 本物は SIGINT で止まると is_error の JSON を出す（2026-12-01 に確かめた形）
		interrupted := `{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s-1","errors":["[ede_diagnostic] stop_reason=tool_use"]}`
		// 止まらなければ、30秒後に回答を出してしまう
		rec := fakeClaude{stdout: okJSON, sleep: 30 * time.Second, onInterrupt: interrupted}.install(t)

		// テストが SIGINT を無視した状態で起動されると（GoLand の Run など）、偽の claude も無視したまま起動し、sh は trap を張れない。
		// slac の main.go と同じく SIGINT を受けておくと、起動する偽の claude は SIGINT を既定の扱いで受け取る。
		sigs := make(chan os.Signal, 1)
		signal.Notify(sigs, os.Interrupt)
		defer signal.Stop(sigs)

		// 上限は、偽の claude が trap を張り終える時間より十分長く（テストを並べて負荷が高いと、sh の起動が遅れる）
		_, err := newClient(t, Options{Timeout: 500 * time.Millisecond}).Ask(t.Context(), bot.Question{Text: "質問", SessionID: "s-1"})

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want context.DeadlineExceeded", err)
		}
		if !rec.interrupted() {
			t.Error("SIGINT を受けていない（SIGKILL だと、claude が Bash で動かしていたコマンドが残る）")
		}
	})
}

func TestNew(t *testing.T) {
	t.Run("slac が付ける引数と、会話の扱いを変える引数は、Options.Args に書けない", func(t *testing.T) {
		for _, args := range [][]string{
			{"-p"},
			{"--output-format", "text"},
			{"--input-format", "stream-json"},
			{"--disallowed-tools", "Read"},
			{"--settings", "{}"},
			{"--append-system-prompt", "x"},
			{"--resume=s-1"}, // = でつないでも同じ
			{"--session-id", "s-1"},
			{"--fork-session"},
			{"--no-session-persistence"},
		} {
			if _, err := New(Options{Timeout: time.Minute, Args: args}); err == nil {
				t.Errorf("New(Args: %q) = nil error, want an error", args)
			}
		}
	})

	t.Run("ほかの引数は書ける", func(t *testing.T) {
		if _, err := New(Options{Timeout: time.Minute, Args: []string{"--model", "opus"}}); err != nil {
			t.Errorf("New(Args: --model opus) = %v, want nil", err)
		}
	})
}

func TestSettings(t *testing.T) {
	var settings struct {
		Permissions struct {
			DisableBypassPermissionsMode string   `json:"disableBypassPermissionsMode"`
			Deny                         []string `json:"deny"`
		} `json:"permissions"`
		Sandbox struct {
			Enabled bool `json:"enabled"`
		} `json:"sandbox"`
	}
	if err := json.Unmarshal(settingsJSON, &settings); err != nil {
		t.Fatalf("settings.json を読めない: %v", err)
	}

	t.Run("Slack に投稿するツール（送る、予約する、ファイルを共有する）を deny で拒否する（コネクタの投稿で、Bot が自分を呼ぶループを防ぐ）", func(t *testing.T) {
		for _, tool := range []string{
			"mcp__claude_ai_Slack__slack_send_message",
			"mcp__claude_ai_Slack__slack_schedule_message",
			"mcp__claude_ai_Slack__slack_complete_file_upload",
		} {
			if !slices.Contains(settings.Permissions.Deny, tool) {
				t.Errorf("deny に %s がない", tool)
			}
		}
	})

	t.Run("bypass で動かせないようにし、サンドボックスをオンにする", func(t *testing.T) {
		if got := settings.Permissions.DisableBypassPermissionsMode; got != "disable" {
			t.Errorf("disableBypassPermissionsMode = %q, want disable", got)
		}
		if !settings.Sandbox.Enabled {
			t.Error("sandbox.enabled = false, want true")
		}
	})
}
