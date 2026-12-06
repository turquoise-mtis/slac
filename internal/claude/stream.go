package claude

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/turquoise-mtis/slac/internal/bot"
)

// result は、stream-json の最後の result のうち、slac が読む部分。--output-format json の出力と同じ欄。
type result struct {
	Result    string          `json:"result"`
	SessionID string          `json:"session_id"`
	IsError   bool            `json:"is_error"`
	Subtype   string          `json:"subtype"`
	Errors    json.RawMessage `json:"errors"` // 型が想定と違っても、result と session_id は読めるように
}

// event は、stream-json の出力の1行（イベント）の種類。ほかの欄の形は種類ごとに違う（system の message は文字列のこともある）ので、
// 種類を見てから、slac が使う種類のイベントだけを、その形で読む。
type event struct {
	Type string `json:"type"`
}

// message は、assistant と user のイベントのうち、slac が読む部分。
type message struct {
	Message struct {
		Content json.RawMessage `json:"content"` // 文字列のこともある
	} `json:"message"`
}

// block は、assistant と user のイベントの content の要素のうち、ツールの始めと終わりを知るのに使う部分。
type block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`          // tool_use の ID
	Name      string          `json:"name"`        // tool_use のツールの名前
	Input     json.RawMessage `json:"input"`       // tool_use の入力。形はツールごとに違う
	ToolUseID string          `json:"tool_use_id"` // tool_result が結果を返す tool_use の ID
	IsError   bool            `json:"is_error"`    // tool_result が失敗か
}

// toolInput は、ツールの入力のうち、タスクの見出しに使う部分。コマンド（command）やファイルの中身（content）は、秘密が入りうるので読まない。
type toolInput struct {
	Description string `json:"description"` // Bash で、何をするかの短い説明
	FilePath    string `json:"file_path"`   // Read、Edit、Write で、読み書きするファイル
}

// places は、claude の作業ディレクトリとホーム。
type places struct{ dir, home string }

// show は、path が作業ディレクトリの下ならそこからのパスに、ホームの下なら ~/ からのパスにする。どちらでもなければそのまま返す。
// 作業ディレクトリを先に見る（ふつうはホームの下にあるので）。ホームの下に ~/ を付けるのは、作業ディレクトリにも
// .claude などがあり、~/.claude/settings.json と作業ディレクトリの .claude/settings.json を見分けるため。
func (p places) show(path string) string {
	if rel, ok := under(path, p.dir); ok {
		return rel
	}
	if rel, ok := under(path, p.home); ok {
		return "~/" + rel
	}
	return path
}

// readStream は、claude -p の stream-json の出力を終わりまで読み、ツールの始め（assistant の tool_use）と
// 終わり（user の tool_result）を onTool に知らせ、最後の result を返す。result がなければ nil。
// 1行が数十KB を超えることがあるので、行ではなく JSON の値ごとに読む。
// slac が使わない種類のイベントと、形が想定と違うイベントは読み飛ばす。JSON として読めない出力のときだけ、読むのをやめてエラーを返す。
func readStream(r io.Reader, onTool func(bot.ToolEvent), pl places) (*result, error) {
	dec := json.NewDecoder(r)
	var last *result
	for {
		var raw json.RawMessage
		if err := dec.Decode(&raw); err == io.EOF {
			return last, nil
		} else if err != nil {
			return last, err
		}

		var e event
		if json.Unmarshal(raw, &e) != nil {
			continue
		}

		switch e.Type {
		case "assistant", "user":
			var m message
			var blocks []block
			if json.Unmarshal(raw, &m) != nil || json.Unmarshal(m.Message.Content, &blocks) != nil {
				continue // message や content が文字列のときなど
			}
			for _, b := range blocks {
				switch {
				case e.Type == "assistant" && b.Type == "tool_use":
					onTool(startEvent(b, pl))
				case e.Type == "user" && b.Type == "tool_result":
					onTool(bot.ToolEvent{ID: b.ToolUseID, Done: true, Failed: b.IsError})
				}
			}
		case "result":
			var res result
			if json.Unmarshal(raw, &res) == nil {
				last = &res
			}
		}
	}
}

// startEvent は、tool_use の b から、ツールの始めの知らせを作る。
// 入力から読むのは、Bash の説明と、Read、Edit、Write のファイルのパスだけ。ほかのツール（MCP など）の description などには、
// 課題の本文のような長い文や秘密が入りうるので読まない。入力が想定と違う形でも、名前だけで知らせる。
func startEvent(b block, pl places) bot.ToolEvent {
	ev := bot.ToolEvent{ID: b.ID, Name: b.Name}
	var in toolInput
	switch b.Name {
	case "Bash":
		if json.Unmarshal(b.Input, &in) == nil {
			ev.Description = in.Description
		}
	case "Read", "Edit", "Write":
		if json.Unmarshal(b.Input, &in) == nil && in.FilePath != "" {
			ev.Path = pl.show(in.FilePath)
		}
	}
	return ev
}

// under は、path が dir の下なら、dir からのパスと true を返す。
func under(path, dir string) (string, bool) {
	if dir == "" {
		return "", false
	}
	rel, ok := strings.CutPrefix(path, strings.TrimSuffix(dir, string(filepath.Separator))+string(filepath.Separator))
	return rel, ok && rel != ""
}

// answer は、最後の result と、claude の終わり方から、回答と session_id を返す。
// claude は失敗も result に書き、そのとき終了コードは0でないので、runErr より先に result を見る。
func answer(out *result, readErr error, stderr string, runErr error) (reply, sessionID string, err error) {
	if out == nil {
		if runErr != nil {
			if msg := strings.TrimSpace(stderr); msg != "" {
				return "", "", errors.New(msg)
			}
			return "", "", fmt.Errorf("run claude -p: %w", runErr)
		}
		if readErr != nil {
			return "", "", fmt.Errorf("read claude -p output: %w", readErr)
		}
		return "", "", errors.New("claude -p printed no result")
	}
	if out.IsError {
		var errs []string
		_ = json.Unmarshal(out.Errors, &errs) // result が空のエラーで中身が入る。文字列の配列でなければ使わない
		// is_error でも session_id は返すので、同じスレッドで続けられる。文は空でない最初のもの。
		msg := cmp.Or(out.Result, strings.Join(errs, "\n"), out.Subtype, "claude -p reported an error")
		return "", out.SessionID, errors.New(msg)
	}
	return out.Result, out.SessionID, nil
}
