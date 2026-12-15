package ginx

import (
	"strings"
	"testing"

	"github.com/raiki02/EG/api/req"
)

func TestTextFieldsMaxLength(t *testing.T) {
	InitValidation()

	tests := []struct {
		name   string
		value  any
		fields []string
	}{
		{
			name:   "活动标题与介绍",
			value:  req.CreateActReq{Title: strings.Repeat("a", 101), Introduce: strings.Repeat("b", 2001)},
			fields: []string{"Title", "Introduce"},
		},
		{
			name:   "帖子标题与介绍",
			value:  req.CreatePostReq{Title: strings.Repeat("a", 101), Introduce: strings.Repeat("b", 2001)},
			fields: []string{"Title", "Introduce"},
		},
		{
			name:   "活动草稿标题与介绍",
			value:  req.CreateActDraftReq{Title: strings.Repeat("a", 101), Introduce: strings.Repeat("b", 2001)},
			fields: []string{"Title", "Introduce"},
		},
		{
			name:   "帖子草稿标题与介绍",
			value:  req.CreatePostDraftReq{Title: strings.Repeat("a", 101), Introduce: strings.Repeat("b", 2001)},
			fields: []string{"Title", "Introduce"},
		},
		{
			name:   "评论内容",
			value:  req.CreateCommentReq{Content: strings.Repeat("a", 1001)},
			fields: []string{"Content"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validate.StructPartial(tt.value, tt.fields...)
			if err == nil {
				t.Fatal("超长文本应校验失败")
			}
			msg := err.Error()
			for _, field := range tt.fields {
				if !strings.Contains(msg, "'"+strings.ToLower(field)+"' failed on the 'max' tag") {
					t.Fatalf("%s 应触发 max 校验，got %v", field, err)
				}
			}
		})
	}

	if err := validate.StructPartial(req.CreatePostReq{Title: strings.Repeat("a", 100), Introduce: strings.Repeat("b", 2000)}, "Title", "Introduce"); err != nil {
		t.Fatalf("边界长度应通过: %v", err)
	}
}
