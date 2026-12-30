package ginx

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/raiki02/EG/api/req"
	"github.com/raiki02/EG/api/resp"
	"github.com/raiki02/EG/internal/errs"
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

	// 中文按字符计数，边界长度必须通过。
	boundary := []struct {
		name   string
		value  any
		fields []string
	}{
		{name: "活动", value: req.CreateActReq{Title: strings.Repeat("中", 100), Introduce: strings.Repeat("文", 2000), LabelForm: req.CreateActLabel{Signer: []req.Signer{{StudentID: "2021000001", Name: "测试"}}}}, fields: []string{"Title", "Introduce"}},
		{name: "帖子", value: req.CreatePostReq{Title: strings.Repeat("中", 100), Introduce: strings.Repeat("文", 2000)}, fields: []string{"Title", "Introduce"}},
		{name: "活动草稿", value: req.CreateActDraftReq{Title: strings.Repeat("中", 100), Introduce: strings.Repeat("文", 2000)}, fields: []string{"Title", "Introduce"}},
		{name: "帖子草稿", value: req.CreatePostDraftReq{Title: strings.Repeat("中", 100), Introduce: strings.Repeat("文", 2000)}, fields: []string{"Title", "Introduce"}},
		{name: "评论", value: req.CreateCommentReq{Content: strings.Repeat("评", 1000)}, fields: []string{"Content"}},
	}
	for _, tt := range boundary {
		t.Run("边界-"+tt.name, func(t *testing.T) {
			if err := validate.StructPartial(tt.value, tt.fields...); err != nil {
				t.Fatalf("边界长度应通过: %v", err)
			}
		})
	}
}

func TestTextFieldsMaxLengthThroughWrapRequest(t *testing.T) {
	InitValidation()
	gin.SetMode(gin.TestMode)

	makeBody := func(field string, fill string, n int) string {
		payload := map[string]any{"title": "ok", "introduce": "ok"}
		if field == "comment" {
			payload = map[string]any{"content": strings.Repeat(fill, n), "parentId": "1", "subject": "act_1"}
		} else {
			payload[field] = strings.Repeat(fill, n)
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	postHandler := WrapRequest(func(c *gin.Context, r req.CreatePostReq) (resp.Resp, error) {
		return ReturnSuccess(nil)
	})
	actDraftHandler := WrapRequest(func(c *gin.Context, r req.CreateActDraftReq) (resp.Resp, error) {
		return ReturnSuccess(nil)
	})
	commentHandler := WrapRequest(func(c *gin.Context, r req.CreateCommentReq) (resp.Resp, error) {
		return ReturnSuccess(nil)
	})

	tests := []struct {
		name    string
		handler gin.HandlerFunc
		body    string
		wantMsg string
	}{
		{name: "帖子标题超长", handler: postHandler, body: makeBody("title", "a", 101), wantMsg: "title 长度不能超过 100"},
		{name: "帖子介绍超长", handler: postHandler, body: makeBody("introduce", "a", 2001), wantMsg: "introduce 长度不能超过 2000"},
		{name: "活动草稿介绍超长", handler: actDraftHandler, body: makeBody("introduce", "a", 2001), wantMsg: "introduce 长度不能超过 2000"},
		{name: "评论内容超长", handler: commentHandler, body: makeBody("comment", "评", 1001), wantMsg: "content 长度不能超过 1000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := serve(t, http.MethodPost, "/x", "/x", tt.handler, tt.body)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", w.Code)
			}
			got := decodeResp(t, w)
			if got.Code != errs.ParamInvalid {
				t.Fatalf("code = %d, want %d", got.Code, errs.ParamInvalid)
			}
			if !strings.Contains(got.Msg, tt.wantMsg) {
				t.Fatalf("msg = %q, want contains %q", got.Msg, tt.wantMsg)
			}
		})
	}
}
