package slackio

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// TestTruncate は、上限までは変えず、超えたら文字（ルーン）の単位で切って、切ったことを末尾に書くことを確かめる。
func TestTruncate(t *testing.T) {
	for _, tt := range []struct{ name, in, want string }{
		{"上限より短い", "答え", "答え"},
		{"ちょうど上限", strings.Repeat("a", maxTextRunes), strings.Repeat("a", maxTextRunes)},
		{"上限を超える", strings.Repeat("a", maxTextRunes+1), strings.Repeat("a", maxTextRunes) + cutNote},
		{"日本語で上限を超える（バイトではなく文字で数える）", strings.Repeat("あ", maxTextRunes+1), strings.Repeat("あ", maxTextRunes) + cutNote},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := truncate(tt.in, maxTextRunes)

			if got != tt.want {
				t.Errorf("%d 文字になった, want %d 文字", utf8.RuneCountInString(got), utf8.RuneCountInString(tt.want))
			}
			if !utf8.ValidString(got) {
				t.Error("文字の途中で切れた")
			}
		})
	}
}
