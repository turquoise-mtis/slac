package bot

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// othersID は、上限を超えたツールをまとめるタスクの ID。
const othersID = "others"

// ToolEvent は、claude がツールを使い始めた、または使い終わったことを表す。
type ToolEvent struct {
	ID          string // ツールの呼び出しの ID。始めと終わりを結びつける
	Name        string // ツールの名前。始めのときだけ入る
	Description string // ツールが何をするかの短い説明
	Path        string // ツールが読み書きするファイルのパス
	Done        bool
	Failed      bool
}

// Task は、回答のメッセージに出すタスク1つ。claude が使ったツール1回を表す。Slack では、カード1枚に見える。
type Task struct {
	ID, Title string
	Status    TaskStatus
	// Details は、タスクを開いたときの行のうち、新しく足す行。Slack は、開いたときの文を置き換えずに後ろに足すので、前に渡した行は入れない。
	// 今は「Other tools (N)」のタスクだけが、まとめたツールの見出しを並べる。
	Details []string
}

// TaskStatus は、タスクの状態。
type TaskStatus string

const (
	TaskRunning TaskStatus = "in_progress"
	TaskDone    TaskStatus = "complete"
	TaskFailed  TaskStatus = "error"
)

// taskList は、回答のメッセージに出すタスクの帳簿。claude のツールの始めと終わりをタスクに反映し、
// まだ Slack に書いていないタスクを覚えておく。Slack には書かず、ロックも持たない（同時に使うときは、progress がロックで守る）。
type taskList struct {
	tasks      []Task         // 出すタスク。並びはツールを使った順
	index      map[string]int // ツールの呼び出しの ID → tasks の位置
	changed    map[int]bool   // まだ Slack に書いていない tasks の位置
	others     []string       // 上限を超えて「Other tools (N)」にまとめたツールの見出し。並びはツールを使った順
	othersSent int            // others のうち、開いたときの行として取り出した数
}

func newTaskList() taskList {
	return taskList{index: map[string]int{}, changed: map[int]bool{}}
}

// maxTasks は、1つの回答に出すタスクの上限（最後の1つは「Other tools (N)」でまとめる、Slack の上限は50）。
// Slack は、タスクが多いと、下に足す回答の文を断る（msg_too_long）。
const maxTasks = 6

// apply は、ツールの始めか終わりの知らせ ev をタスクに反映する。タスクが変わったら true を返す。
// 始めは、タスクを進行中で足す（上限を超えたら、最後のタスク「Other tools (N)」の数を増やし、そのツールの見出しを覚えておく）。
// 終わりは、そのタスクを完了か失敗にする。
// 同じツールの2回目の始めと、「Other tools (N)」にまとめたツールの終わりでは、何も変えない。
func (l *taskList) apply(ev ToolEvent) bool {
	if ev.Done {
		i, ok := l.index[ev.ID]
		if !ok {
			return false // 上限を超えて「Other tools (N)」にまとめたツール
		}
		l.tasks[i].Status = TaskDone
		if ev.Failed {
			l.tasks[i].Status = TaskFailed
		}
		l.changed[i] = true
		return true
	}

	if _, ok := l.index[ev.ID]; ok {
		return false
	}

	if len(l.tasks) < maxTasks-1 {
		l.index[ev.ID] = len(l.tasks)
		l.tasks = append(l.tasks, Task{ID: fmt.Sprintf("t%d", len(l.tasks)+1), Title: toolTitle(ev), Status: TaskRunning})
		l.changed[len(l.tasks)-1] = true
		return true
	}

	if len(l.tasks) < maxTasks {
		l.tasks = append(l.tasks, Task{ID: othersID, Status: TaskRunning})
	}
	l.others = append(l.others, toolTitle(ev))
	l.tasks[maxTasks-1].Title = fmt.Sprintf("Other tools (%d)", len(l.others))
	l.changed[maxTasks-1] = true
	return true
}

// takeChanged は、まだ Slack に書いていないタスクを、並びどおりに取り出し、書いたことにする。
// 「Other tools (N)」のタスクには、開いたときの行のうち、まだ取り出していない行だけを入れる。
func (l *taskList) takeChanged() []Task {
	var tasks []Task
	for i, t := range l.tasks {
		if !l.changed[i] {
			continue
		}
		if t.ID == othersID {
			t.Details = l.takeOtherDetails()
		}
		tasks = append(tasks, t)
	}
	clear(l.changed)
	return tasks
}

const (
	// maxOtherDetails は、「Other tools (N)」のタスクを開いたときに並べる見出しの数。
	// Slack は開いたときの文を後ろに足すだけで消せないので、超えたら「(rest omitted)」を1度だけ足す。
	maxOtherDetails = 30
	// omittedLine は、maxOtherDetails を超えたときに、開いたときの行の最後に足す行。
	omittedLine = "(rest omitted)"
)

// takeOtherDetails は、「Other tools (N)」を開いたときの行のうち、まだ取り出していない行を返し、取り出したことにする。
// 行は maxOtherDetails 個までにし、超えたら omittedLine を1度だけ足す。
func (l *taskList) takeOtherDetails() []string {
	from, to := l.othersSent, len(l.others)
	l.othersSent = to
	var lines []string
	if from < maxOtherDetails {
		lines = append(lines, l.others[from:min(to, maxOtherDetails)]...)
	}
	if from <= maxOtherDetails && to > maxOtherDetails { // 上限を超えた回だけ足す
		lines = append(lines, omittedLine)
	}
	return lines
}

// finishRunning は、終わりの知らせが来ていないタスクを、ok なら完了、そうでなければ失敗にする。
// claude が答え終わったとき（ok）と、時間切れなどで止まったときに使う。
func (l *taskList) finishRunning(ok bool) {
	for i := range l.tasks {
		if l.tasks[i].Status == TaskRunning {
			l.tasks[i].Status = TaskFailed
			if ok {
				l.tasks[i].Status = TaskDone
			}
			l.changed[i] = true
		}
	}
}

const (
	// maxTitleRunes は、タスクの見出しの上限の字数。Slack は見出しを切らずに全部出すので、slac が切る。
	maxTitleRunes  = 100
	titleSeparator = ": "
)

// toolTitle は、ツールの始めの知らせ ev から、タスクの見出しを作る。
// 説明かパスがあれば「名前: 説明」「名前: パス」にする（例：Bash: Read the slac README file、Read: hoge/fuga/README.md）。
// 長すぎるときは、説明は後ろを、パスは前を削る。
func toolTitle(ev ToolEvent) string {
	name := toolName(ev.Name)

	detail, isPath := oneLine(ev.Description), false
	if detail == "" {
		detail, isPath = oneLine(ev.Path), true
	}
	if detail == "" {
		return name
	}

	room := maxTitleRunes - utf8.RuneCountInString(name) - len(titleSeparator)
	if room < 2 {
		return name
	}
	if isPath {
		return name + titleSeparator + keepTail(detail, room)
	}
	return name + titleSeparator + keepHead(detail, room)
}

// toolName は、ツールの名前を見出し向けにする。
// MCP のツール（mcp__<サーバー>__<ツール>）は「<サーバー>: <ツール>」にする（claude.ai のコネクタは claude_ai_ を除く）。
func toolName(name string) string {
	if name == "" {
		return "Tool"
	}
	rest, ok := strings.CutPrefix(name, "mcp__")
	if !ok {
		return name
	}
	server, tool, ok := strings.Cut(rest, "__")
	if !ok || server == "" || tool == "" {
		return name
	}
	return strings.ReplaceAll(strings.TrimPrefix(server, "claude_ai_"), "_", " ") + ": " + tool
}

// oneLine は、改行やタブを含む空白の並びを1つの空白にし、前後の空白を除く。見出しは1行で出すため。
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// keepHead は、s が n 字を超えたら、前の n-1 字と「…」にする。
func keepHead(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// keepTail は、s が n 字を超えたら、「…」と後ろの n-1 字にする。
func keepTail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n+1:])
}
