---
paths:
  - "**/*_test.go"
---

# Go のテストの書き方
テストを読んで「どの場面で、何を確かめているか」が分かるようにする。Go の FAQ（テストは Go で書く）と Google の Go Style Guide（アサーションのライブラリを使わない）に合わせ、標準の `testing` で書く。

## 使うもの
- 標準の `testing`。ginkgo、gomega、testify は使わない。テストのための別の小さな言語を持ち込まないため
- 値を比べるのは `github.com/google/go-cmp/cmp`。失敗の文は `"投稿 (-want +got):\n%s"` のように、何を比べたかと差分を出す
- bot のインターフェース（`Poster`、`Stream`、`Asker`）の偽物は、moq が作る `internal/bot/mock_test.go` を使い、手で書かない。インターフェースを変えたら `make generate` で作り直す
- 外の API は `httptest` で偽物を立てる（例：`internal/slackio/stream_test.go` の `fakeSlack`）。claude は、PATH の先頭に置く偽のスクリプトで動かす（例：`internal/claude/claude_test.go` の `fakeClaude`）

## ケースの書き方
- 場面ごとに `t.Run` を分ける。名前は「何をしたら、どうなる」を日本語で書く（例：`"時間切れなら、止めたことを投稿する"`）
- ケースの中は、準備、実行、確認の順に並べ、空行で区切る
- 表（テーブルテスト）を使うのは、入力と出力が素直に対応する関数だけにする（`stripMention`、`toolTitle`、`toMessage` など）。準備や確認がケースごとに違うものは、表にせず `t.Run` を並べる
- 期待する値は、意味を詰め込んだ文字列（`"D1/2.0:eyes"` など）にせず、小さな構造体で書く。偽物の記録から確かめたい値だけを取り出す関数を用意する（例：`internal/bot/bot_test.go` の `postsOf`）
- goroutine や時間で動くもの（途中経過の書き足しなど）は、`testing/synctest` の `synctest.Test` の中で動かす。`synctest.Wait` でほかの goroutine が止まるまで待ち、`time.Sleep` で偽物の時計を進めるので、決まった順で、実際には待たずに確かめられる（例：`internal/bot/progress_test.go`）
  - 始めた goroutine は、ケースの終わりまでに止める（progress なら `finish` を呼ぶ）。残ると `synctest.Test` がデッドロックとして失敗する

## ファイル
- テストのファイルは、元のファイルと1対1にする（`progress.go` と `progress_test.go`）
- テストの中だけで使う関数や型は、それを使うテストのファイルに置く
