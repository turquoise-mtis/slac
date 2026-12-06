package bot

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/go-cmp/cmp"
)

// fullTaskList は、タスクにできる上限（maxTasks-1 個）まで、終わったツールのタスクが並んだ帳簿を返す。
// 変わったタスクは取り出してあるので、次の takeChanged には、この後に変わったタスクだけが出る。
func fullTaskList() taskList {
	l := newTaskList()
	for i := range maxTasks - 1 {
		l.apply(ToolEvent{ID: fmt.Sprint(i), Name: "Read"})
		l.apply(ToolEvent{ID: fmt.Sprint(i), Done: true})
	}
	l.takeChanged()
	return l
}

func TestTaskListApply(t *testing.T) {
	t.Run("ツールを使い始めたら、進行中のタスクを、使った順に t1、t2 と足し、true を返す", func(t *testing.T) {
		l := newTaskList()

		changed1 := l.apply(ToolEvent{ID: "u1", Name: "Bash"})
		changed2 := l.apply(ToolEvent{ID: "u2", Name: "mcp__esa__esa_get_post"})

		if !changed1 || !changed2 {
			t.Errorf("apply = %v, %v, want true, true", changed1, changed2)
		}
		want := []Task{
			{ID: "t1", Title: "Bash", Status: TaskRunning},
			{ID: "t2", Title: "esa: esa_get_post", Status: TaskRunning},
		}
		if diff := cmp.Diff(want, l.takeChanged()); diff != "" {
			t.Errorf("タスク (-want +got):\n%s", diff)
		}
	})

	t.Run("ツールが終わったら、そのタスクを完了にし、失敗したなら失敗にする", func(t *testing.T) {
		l := newTaskList()
		l.apply(ToolEvent{ID: "u1", Name: "Bash"})
		l.apply(ToolEvent{ID: "u2", Name: "Read"})
		l.takeChanged()

		changed1 := l.apply(ToolEvent{ID: "u1", Done: true})
		changed2 := l.apply(ToolEvent{ID: "u2", Done: true, Failed: true})

		if !changed1 || !changed2 {
			t.Errorf("apply = %v, %v, want true, true", changed1, changed2)
		}
		want := []Task{
			{ID: "t1", Title: "Bash", Status: TaskDone},
			{ID: "t2", Title: "Read", Status: TaskFailed},
		}
		if diff := cmp.Diff(want, l.takeChanged()); diff != "" {
			t.Errorf("タスク (-want +got):\n%s", diff)
		}
	})

	t.Run("同じツールの始めがもう一度来たら、タスクを足さず、false を返す", func(t *testing.T) {
		l := newTaskList()
		l.apply(ToolEvent{ID: "u1", Name: "Bash"})
		l.takeChanged()

		changed := l.apply(ToolEvent{ID: "u1", Name: "Bash"})

		if changed {
			t.Error("apply = true, want false")
		}
		if got := l.takeChanged(); len(got) != 0 {
			t.Errorf("変わったタスク = %+v, want なし", got)
		}
	})

	t.Run("上限を超えたツールは、最後のタスク「Other tools (N)」にまとめ、そのツールの見出しを開いたときの行に並べる", func(t *testing.T) {
		l := newTaskList()

		for i := range maxTasks + 1 { // タスクにできるのは maxTasks-1 回まで。残りの2回が「Other tools」になる
			l.apply(ToolEvent{ID: fmt.Sprint(i), Name: "Read", Path: fmt.Sprintf("f%d.go", i)})
		}

		got := l.takeChanged()
		if len(got) != maxTasks {
			t.Fatalf("タスクの数 = %d, want %d", len(got), maxTasks)
		}
		want := []Task{
			{ID: fmt.Sprintf("t%d", maxTasks-1), Title: fmt.Sprintf("Read: f%d.go", maxTasks-2), Status: TaskRunning},
			{
				ID: othersID, Title: "Other tools (2)", Status: TaskRunning,
				Details: []string{fmt.Sprintf("Read: f%d.go", maxTasks-1), fmt.Sprintf("Read: f%d.go", maxTasks)},
			},
		}
		if diff := cmp.Diff(want, got[maxTasks-2:]); diff != "" {
			t.Errorf("最後の2つのタスク (-want +got):\n%s", diff)
		}
	})

	t.Run("「Other tools (N)」にまとめるツールがまた始まったら、その数を増やし、開いたときの行には新しい見出しだけを入れる（Slack は後ろに足すので）", func(t *testing.T) {
		l := fullTaskList()
		l.apply(ToolEvent{ID: "x1", Name: "Read"})
		l.takeChanged()

		changed := l.apply(ToolEvent{ID: "x2", Name: "Bash", Description: "Run tests"})

		if !changed {
			t.Error("apply = false, want true")
		}
		want := []Task{{ID: othersID, Title: "Other tools (2)", Status: TaskRunning, Details: []string{"Bash: Run tests"}}}
		if diff := cmp.Diff(want, l.takeChanged()); diff != "" {
			t.Errorf("変わったタスク (-want +got):\n%s", diff)
		}
	})

	t.Run("「Other tools (N)」を開いたときの行は上限までにし、超えたら「(rest omitted)」を1度だけ足す", func(t *testing.T) {
		l := fullTaskList()
		for i := range maxOtherDetails - 1 {
			l.apply(ToolEvent{ID: fmt.Sprintf("x%d", i), Name: "Read", Path: fmt.Sprintf("f%d.go", i)})
		}
		l.takeChanged()

		for i := range 3 { // 上限まで残り1つのところに3つ来る
			l.apply(ToolEvent{ID: fmt.Sprintf("y%d", i), Name: "Read", Path: fmt.Sprintf("g%d.go", i)})
		}
		first := l.takeChanged()
		l.apply(ToolEvent{ID: "z", Name: "Read"})
		second := l.takeChanged()

		wantFirst := []Task{{ID: othersID, Title: fmt.Sprintf("Other tools (%d)", maxOtherDetails+2), Status: TaskRunning, Details: []string{"Read: g0.go", omittedLine}}}
		if diff := cmp.Diff(wantFirst, first); diff != "" {
			t.Errorf("上限を超えたときに変わったタスク (-want +got):\n%s", diff)
		}
		wantSecond := []Task{{ID: othersID, Title: fmt.Sprintf("Other tools (%d)", maxOtherDetails+3), Status: TaskRunning}}
		if diff := cmp.Diff(wantSecond, second); diff != "" {
			t.Errorf("上限を超えた後に変わったタスク (-want +got):\n%s", diff)
		}
	})

	t.Run("「Other tools (N)」にまとめたツールが終わっても、タスクを変えず、false を返す", func(t *testing.T) {
		l := fullTaskList()
		l.apply(ToolEvent{ID: "x1", Name: "Read"})
		l.takeChanged()

		changed := l.apply(ToolEvent{ID: "x1", Done: true})

		if changed {
			t.Error("apply = true, want false")
		}
		if got := l.takeChanged(); len(got) != 0 {
			t.Errorf("変わったタスク = %+v, want なし", got)
		}
	})
}

func TestTaskListTakeChanged(t *testing.T) {
	t.Run("変わったタスクだけを、知らせの順ではなく、タスクの並びどおりに取り出す", func(t *testing.T) {
		l := newTaskList()
		l.apply(ToolEvent{ID: "u1", Name: "Bash"})
		l.apply(ToolEvent{ID: "u2", Name: "Read"})
		l.apply(ToolEvent{ID: "u3", Name: "Grep"})
		l.takeChanged()
		l.apply(ToolEvent{ID: "u3", Done: true})
		l.apply(ToolEvent{ID: "u1", Done: true})

		got := l.takeChanged()

		want := []Task{
			{ID: "t1", Title: "Bash", Status: TaskDone},
			{ID: "t3", Title: "Grep", Status: TaskDone},
		}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("取り出したタスク (-want +got):\n%s", diff)
		}
	})

	t.Run("取り出す前に同じタスクが何回変わっても、取り出すのは今の状態の1つだけ", func(t *testing.T) {
		l := newTaskList()
		l.apply(ToolEvent{ID: "u1", Name: "Bash"})
		l.apply(ToolEvent{ID: "u1", Done: true})

		got := l.takeChanged()

		if diff := cmp.Diff([]Task{{ID: "t1", Title: "Bash", Status: TaskDone}}, got); diff != "" {
			t.Errorf("取り出したタスク (-want +got):\n%s", diff)
		}
	})

	t.Run("一度取り出したタスクは、次に変わるまで取り出さない", func(t *testing.T) {
		l := newTaskList()
		l.apply(ToolEvent{ID: "u1", Name: "Bash"})
		l.takeChanged()

		got := l.takeChanged()

		if len(got) != 0 {
			t.Errorf("取り出したタスク = %+v, want なし", got)
		}
	})
}

func TestTaskListFinishRunning(t *testing.T) {
	t.Run("ok なら、終わっていないタスクを完了にする。終わったタスクは変えない", func(t *testing.T) {
		l := newTaskList()
		l.apply(ToolEvent{ID: "u1", Name: "Bash"})
		l.apply(ToolEvent{ID: "u2", Name: "Read"})
		l.apply(ToolEvent{ID: "u2", Done: true, Failed: true})
		l.takeChanged()

		l.finishRunning(true)

		if diff := cmp.Diff([]Task{{ID: "t1", Title: "Bash", Status: TaskDone}}, l.takeChanged()); diff != "" {
			t.Errorf("変わったタスク (-want +got):\n%s", diff)
		}
	})

	t.Run("ok でなければ、終わっていないタスクを失敗にする。終わったタスクは変えない", func(t *testing.T) {
		l := newTaskList()
		l.apply(ToolEvent{ID: "u1", Name: "Bash"})
		l.apply(ToolEvent{ID: "u2", Name: "Read"})
		l.apply(ToolEvent{ID: "u2", Done: true})
		l.takeChanged()

		l.finishRunning(false)

		if diff := cmp.Diff([]Task{{ID: "t1", Title: "Bash", Status: TaskFailed}}, l.takeChanged()); diff != "" {
			t.Errorf("変わったタスク (-want +got):\n%s", diff)
		}
	})

	t.Run("「Other tools (N)」のタスクは、終わりの知らせでは変わらないので、ここで ok に合わせる。開いたときの行は、もう取り出したので入れない", func(t *testing.T) {
		l := fullTaskList()
		l.apply(ToolEvent{ID: "x1", Name: "Read"})
		l.apply(ToolEvent{ID: "x1", Done: true})
		l.takeChanged()

		l.finishRunning(true)

		if diff := cmp.Diff([]Task{{ID: othersID, Title: "Other tools (1)", Status: TaskDone}}, l.takeChanged()); diff != "" {
			t.Errorf("変わったタスク (-want +got):\n%s", diff)
		}
	})
}

func TestToolTitle(t *testing.T) {
	for _, tt := range []struct {
		ev   ToolEvent
		want string
	}{
		{ToolEvent{Name: "Bash"}, "Bash"},
		{ToolEvent{Name: "mcp__claude_ai_Slack__slack_read_thread"}, "Slack: slack_read_thread"},     // claude.ai のコネクタは claude_ai_ を除く
		{ToolEvent{Name: "mcp__claude_ai_Google_Drive__search_files"}, "Google Drive: search_files"}, // _ は空白にする
		{ToolEvent{Name: "mcp__esa__esa_get_post"}, "esa: esa_get_post"},
		{ToolEvent{Name: "mcp__broken"}, "mcp__broken"}, // 形が違えばそのまま
		{ToolEvent{}, "Tool"},
		{ToolEvent{Name: "Bash", Description: "Read the slac README file"}, "Bash: Read the slac README file"},
		{ToolEvent{Name: "Read", Path: "fourth/myapp/README.md"}, "Read: fourth/myapp/README.md"},
		{ToolEvent{Name: "Bash", Description: " Run\n  tests\t"}, "Bash: Run tests"}, // 1行にする
	} {
		if got := toolTitle(tt.ev); got != tt.want {
			t.Errorf("toolTitle(%+v) = %q, want %q", tt.ev, got, tt.want)
		}
	}
}

func TestToolTitleLong(t *testing.T) {
	t.Run("長い説明は、後ろを削って「…」を付け、上限の字数にする", func(t *testing.T) {
		got := toolTitle(ToolEvent{Name: "Bash", Description: "Run " + strings.Repeat("あ", maxTitleRunes)})

		n := utf8.RuneCountInString(got)
		if !strings.HasPrefix(got, "Bash: Run あ") || !strings.HasSuffix(got, "あ…") || n != maxTitleRunes {
			t.Errorf("toolTitle = %q（%d 字）, want 「Bash: Run あ」で始まり「あ…」で終わる %d 字", got, n, maxTitleRunes)
		}
	})

	t.Run("長いパスは、前を削って「…」を付け、上限の字数にする（後ろのファイル名を残す）", func(t *testing.T) {
		got := toolTitle(ToolEvent{Name: "Read", Path: strings.Repeat("dir/", maxTitleRunes) + "main.go"})

		n := utf8.RuneCountInString(got)
		if !strings.HasPrefix(got, "Read: …") || !strings.HasSuffix(got, "/main.go") || n != maxTitleRunes {
			t.Errorf("toolTitle = %q（%d 字）, want 「Read: …」で始まり「/main.go」で終わる %d 字", got, n, maxTitleRunes)
		}
	})
}
