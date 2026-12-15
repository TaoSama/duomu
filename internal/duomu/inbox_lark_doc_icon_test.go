package duomu

import (
	"testing"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkDocIconType(t *testing.T) {
	for _, tt := range []struct {
		name, source, preview, want string
		feedType                    int
	}{
		{name: "stored feed type", feedType: 2, want: "sheet"},
		{name: "unknown feed with board URL", feedType: 99, source: "https://demo.feishu.cn/board/example", want: "board"},
		{name: "wiki wrapper with known target", feedType: 4, source: "https://demo.feishu.cn/wiki/example", want: "mindnote"},
		{name: "unresolved wiki", feedType: 7, source: "https://demo.feishu.cn/wiki/example", want: "wiki"},
		{name: "legacy source", preview: "查看文档（https://demo.feishu.cn/file/example）", want: "file"},
		{name: "legacy without source"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			conv := InboxConv{Preview: tt.preview}
			if tt.feedType != 0 {
				conv.Doc = &extproto.LarkDocSource{Type: tt.feedType, URL: tt.source}
			}
			if got := larkDocIconType(conv); got != tt.want {
				t.Fatalf("icon type = %q, want %q", got, tt.want)
			}
		})
	}
}
