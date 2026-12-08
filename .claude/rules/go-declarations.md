---
paths:
  - "**/*.go"
---

# Go の宣言の置き場所
Go に決まった並び順はないので、このプロジェクトでは次のとおりにそろえる。Uber の Go Style Guide（Function Grouping and Ordering）と、標準ライブラリの書き方に合わせた。

## ファイルの中の並び
1. import の後に、メソッドを持たない型（データの型）とインターフェースを置く
2. その後に、メソッドを持つ型を置き、その直後にその型の `New`（コンストラクタ）とメソッドを置く。1つのファイルに複数あれば、型ごとにこのまとまりを繰り返す
3. 最後に、どの型にも属さない小さな関数を置く。呼ばれる順に、だいたい並べる（呼ぶ側を上から読みながら、下の関数を同じ順に追えるようにするため。Uber の Function Grouping and Ordering の「rough call order」）

- 型は、それを使う関数より前に置く（引数や戻り値に使う型、ほかの型のフィールドになる型など）
- メソッドの並びの間に、ほかの型のメソッドや小さな関数を挟まない。そのメソッドだけが使う定数や変数は挟んでよい（下の「定数と変数」）

## 定数と変数
- 1つの関数（メソッド）だけが使うものは、その関数の直前に置く（標準ライブラリの書き方）
- 複数の関数やファイルが使うものは、ファイルの先頭（import の後）に置く
- `//go:embed` の変数も同じ。使う関数が1つなら、その直前に置く

## 型を置くファイル
- 型は、それを主に使うコードのファイルに置く（例：途中経過のタスクの `Task` は `tasklist.go`、`Stream` は `progress.go`）
- `model.go`、`types.go`、`dto.go` のような、型だけを集めたファイルやパッケージは作らない

## 例（`internal/bot/bot.go`）
```go
type Message struct{ ... }      // 1. データの型とインターフェース
type Poster interface{ ... }
type Asker interface{ ... }
type Question struct{ ... }
type Config struct{ ... }
type job struct{ ... }

type Bot struct{ ... }          // 2. メソッドを持つ型 → New → メソッド
func New(...) *Bot { ... }
func (b *Bot) Handle(...) { ... }
func (b *Bot) Wait() { ... }
func (b *Bot) mark(...) { ... }
func (b *Bot) unreact(...) { ... }
func (b *Bot) enqueue(...) { ... }
func (b *Bot) work(...) { ... }
func (b *Bot) next(...) (*job, bool) { ... }

const (                         // answer だけが使う定数は、answer の直前
	maxErrorRunes = 500
	workingStatus = "is working…"
	stoppedText   = "Error: stopped because slac was shut down. ..."
)

func (b *Bot) answer(...) bool { ... }
func (b *Bot) acquire(...) bool { ... }
func (b *Bot) setStatus(...) { ... }
func (b *Bot) post(...) { ... }

func stripMention(...) string { ... } // 3. 小さな関数。Handle と answer が呼ぶ順に並べる
func ignored(...) bool { ... }
func threadOf(...) string { ... }
var sessionNamespace = ...            // 1つの関数だけが使う変数は、その関数の直前
func sessionIDOf(...) string { ... }
var basePrompt string
func promptFor(...) string { ... }
```
