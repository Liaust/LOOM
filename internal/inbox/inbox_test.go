package inbox

import (
	"strings"
	"testing"
)

func TestInlineCapture(t *testing.T) {
	in := Capture{ID: "ff24546e-65de-4e16-b168-460ffaf69895", Root: "box", BoxID: "box_personal",
		TaskTitle: "Review", Content: "First ![a.pdf](inbox:1) then ![b.png](inbox:2).", Uploads: []string{"desktop_upload_a", "desktop_upload_b"}}
	if in.TaskBody() != "" {
		t.Fatal("legacy body exposed")
	}
	in.ShareTaskBody = true
	if in.Validate() != nil || in.TaskBody() != strings.ReplaceAll(in.Content, "inbox:", "inbox:box_personal/"+in.ID+"/") {
		t.Fatal("lost attachment placement")
	}
	in.Content = strings.Repeat("x", 32001)
	if in.Validate() == nil {
		t.Fatal("oversize body accepted")
	}
}
