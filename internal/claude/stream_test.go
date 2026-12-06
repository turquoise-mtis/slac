package claude

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/turquoise-mtis/slac/internal/bot"
)

// toolsJSON は、ツールを2回使ってから答えたときの stream-json の出力。
// 2回目のツールは失敗する。slac が読まないイベントと、content が文字列の user のイベントも混ぜる。
const toolsJSON = `{"type":"system","subtype":"init","session_id":"s-1","tools":["Bash","Read"]}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"ls","description":"List files"}}]},"parent_tool_use_id":null}
{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"a.txt","is_error":false}]}}
{"type":"user","message":{"content":"文字列の content"}}
{"type":"assistant","message":{"content":[{"type":"text","text":"読みます"},{"type":"tool_use","id":"toolu_2","name":"mcp__claude_ai_Slack__slack_read_thread","input":{}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"channel_not_found","is_error":true}]}}
` + okJSON + "\n"

func TestReadStream(t *testing.T) {
	t.Run("ツールの始め（tool_use）と終わり（tool_result）を、出た順に知らせ、最後の result を返す", func(t *testing.T) {
		var got []bot.ToolEvent

		res, err := readStream(strings.NewReader(toolsJSON), func(ev bot.ToolEvent) { got = append(got, ev) }, places{})
		if err != nil {
			t.Fatal(err)
		}

		want := []bot.ToolEvent{
			{ID: "toolu_1", Name: "Bash", Description: "List files"},
			{ID: "toolu_1", Done: true},
			{ID: "toolu_2", Name: "mcp__claude_ai_Slack__slack_read_thread"},
			{ID: "toolu_2", Done: true, Failed: true},
		}

		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("知らせたこと (-want +got):\n%s", diff)
		}
		if res == nil || res.Result != "答えです" || res.SessionID != "s-1" {
			t.Errorf("result = %+v, want 答えです（s-1）", res)
		}
	})

	t.Run("入力からは、Bash の説明と、Read、Edit、Write のファイルのパスだけを知らせる。パスは作業ディレクトリかホームからにする", func(t *testing.T) {
		out := `{"type":"assistant","message":{"content":[
{"type":"tool_use","id":"u1","name":"Read","input":{"file_path":"/work/fourth/README.md","limit":10}},
{"type":"tool_use","id":"u2","name":"Write","input":{"file_path":"/home/me/.claude/x.md","content":"秘密"}},
{"type":"tool_use","id":"u3","name":"Edit","input":{"file_path":"/tmp/a.txt","old_string":"a","new_string":"b"}},
{"type":"tool_use","id":"u4","name":"mcp__jira__create_issue","input":{"description":"課題の本文"}},
{"type":"tool_use","id":"u5","name":"Bash","input":{"command":"ls","description":{"not":"a string"}}}
]}}`
		var got []bot.ToolEvent

		_, err := readStream(strings.NewReader(out), func(ev bot.ToolEvent) { got = append(got, ev) }, places{dir: "/work", home: "/home/me"})
		if err != nil {
			t.Fatal(err)
		}

		want := []bot.ToolEvent{
			{ID: "u1", Name: "Read", Path: "fourth/README.md"},
			{ID: "u2", Name: "Write", Path: "~/.claude/x.md"},
			{ID: "u3", Name: "Edit", Path: "/tmp/a.txt"},
			{ID: "u4", Name: "mcp__jira__create_issue"}, // ほかのツールの description は読まない
			{ID: "u5", Name: "Bash"},                    // 入力の形が違っても、名前だけで知らせる
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("知らせたこと (-want +got):\n%s", diff)
		}
	})

	t.Run("result が2つあれば、後のほうを返す（バックグラウンドで動かした処理の知らせで、次のターンが始まったとき）", func(t *testing.T) {
		out := `{"type":"result","result":"前の回答","session_id":"s-1"}` + "\n" + `{"type":"result","result":"後の回答","session_id":"s-1"}`

		res, err := readStream(strings.NewReader(out), func(bot.ToolEvent) {}, places{})

		if err != nil || res == nil || res.Result != "後の回答" {
			t.Errorf("readStream = (%+v, %v), want 後の回答", res, err)
		}
	})

	t.Run("欄の形が想定と違うイベントは読み飛ばし、後のイベントを読み続ける", func(t *testing.T) {
		out := `{"type":"system","subtype":"notification","message":"文字列の message"}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"u1","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","message":"文字列の message"}
{"type":"other","result":{"not":"a string"}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"u1","content":"a.txt"}]}}
` + okJSON
		var got []bot.ToolEvent

		res, err := readStream(strings.NewReader(out), func(ev bot.ToolEvent) { got = append(got, ev) }, places{})
		if err != nil {
			t.Fatal(err)
		}

		want := []bot.ToolEvent{{ID: "u1", Name: "Bash"}, {ID: "u1", Done: true}}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("知らせたこと (-want +got):\n%s", diff)
		}
		if res == nil || res.Result != "答えです" {
			t.Errorf("result = %+v, want 答えです", res)
		}
	})

	t.Run("result がなければ nil を返す", func(t *testing.T) {
		res, err := readStream(strings.NewReader(`{"type":"system","subtype":"init"}`), func(bot.ToolEvent) {}, places{})

		if res != nil || err != nil {
			t.Errorf("readStream = (%+v, %v), want (nil, nil)", res, err)
		}
	})

	t.Run("JSON でない出力なら、そこで読むのをやめてエラーを返す", func(t *testing.T) {
		_, err := readStream(strings.NewReader("Error: something\n"), func(bot.ToolEvent) {}, places{})

		if err == nil {
			t.Error("err = nil, want an error")
		}
	})
}

func TestPlacesShow(t *testing.T) {
	pl := places{dir: "/home/me/work", home: "/home/me"}
	for _, tt := range []struct {
		pl         places
		path, want string
	}{
		{pl, "/home/me/work/fourth/myapp/README.md", "fourth/myapp/README.md"},                        // 作業ディレクトリの下
		{pl, "/home/me/.claude/skills/commit-push/SKILL.md", "~/.claude/skills/commit-push/SKILL.md"}, // ホームの下
		{pl, "/home/me/work2/a.go", "~/work2/a.go"},                                                   // 名前の頭が同じだけの隣のディレクトリは、作業ディレクトリの下ではない
		{pl, "/home/me/work", "~/work"},                                                               // 作業ディレクトリそのもの
		{pl, "/tmp/a.txt", "/tmp/a.txt"},                                                              // どちらの下でもなければそのまま
		{places{}, "/home/me/a.go", "/home/me/a.go"},                                                  // 場所が分からなければそのまま
		{places{dir: "/home/me/work/"}, "/home/me/work/a.go", "a.go"},                                 // 作業ディレクトリの末尾に / があっても同じ
	} {
		if got := tt.pl.show(tt.path); got != tt.want {
			t.Errorf("%+v.show(%q) = %q, want %q", tt.pl, tt.path, got, tt.want)
		}
	}
}

func TestAnswer(t *testing.T) {
	exitErr := errors.New("exit status 1")

	t.Run("result の文を回答にし、session_id を返す", func(t *testing.T) {
		reply, sessionID, err := answer(&result{Result: "答えです", SessionID: "s-1"}, nil, "", nil)

		if reply != "答えです" || sessionID != "s-1" || err != nil {
			t.Errorf("answer = (%q, %q, %v), want (答えです, s-1, nil)", reply, sessionID, err)
		}
	})

	t.Run("is_error なら、result の文をエラーにし、session_id は返す（同じスレッドで続けられる）", func(t *testing.T) {
		_, sessionID, err := answer(&result{IsError: true, Result: "Failed to authenticate", SessionID: "s-1"}, nil, "", exitErr)

		if err == nil || err.Error() != "Failed to authenticate" || sessionID != "s-1" {
			t.Errorf("answer = (_, %q, %v), want (s-1, Failed to authenticate)", sessionID, err)
		}
	})

	t.Run("is_error で result が空なら、errors の文をエラーにする", func(t *testing.T) {
		_, _, err := answer(&result{IsError: true, Errors: []byte(`["first","second"]`)}, nil, "", exitErr)

		if err == nil || err.Error() != "first\nsecond" {
			t.Errorf("err = %v, want first と second", err)
		}
	})

	t.Run("is_error で errors の形が違えば、subtype をエラーにする", func(t *testing.T) {
		_, _, err := answer(&result{IsError: true, Subtype: "error_during_execution", Errors: []byte(`"boom"`)}, nil, "", exitErr)

		if err == nil || err.Error() != "error_during_execution" {
			t.Errorf("err = %v, want error_during_execution", err)
		}
	})

	t.Run("result がなく失敗で終わったら、stderr の文をエラーにする", func(t *testing.T) {
		_, _, err := answer(nil, nil, "No conversation found with session ID: s-1\n", exitErr)

		if err == nil || err.Error() != "No conversation found with session ID: s-1" {
			t.Errorf("err = %v, want stderr の文", err)
		}
	})

	t.Run("result がなく、stderr も空で失敗で終わったら、終わり方をエラーにする", func(t *testing.T) {
		_, _, err := answer(nil, nil, "", exitErr)

		if err == nil || err.Error() != "run claude -p: exit status 1" {
			t.Errorf("err = %v, want run claude -p: exit status 1", err)
		}
	})

	t.Run("result がなく、成功で終わったが出力を読めなかったら、読めなかったことをエラーにする", func(t *testing.T) {
		_, _, err := answer(nil, errors.New("invalid character 'E'"), "", nil)

		if err == nil || err.Error() != "read claude -p output: invalid character 'E'" {
			t.Errorf("err = %v, want read claude -p output: invalid character 'E'", err)
		}
	})

	t.Run("result がなく、成功で終わったら、result がないことをエラーにする", func(t *testing.T) {
		_, _, err := answer(nil, nil, "", nil)

		if err == nil || err.Error() != "claude -p printed no result" {
			t.Errorf("err = %v, want claude -p printed no result", err)
		}
	})
}
