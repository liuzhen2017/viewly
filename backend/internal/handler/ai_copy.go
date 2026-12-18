package handler

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"viewly/internal/model"
)

// AI 文案层 — publish titles/hashtags for clips (and promo captions, see
// promo.go). Two modes:
//   configured (ai.endpoint + ai.api_key + ai.model): one OpenAI-compatible
//     chat call returns a JSON array;
//   fallback: deterministic hook templates so the studio works with zero
//     keys (also covers API errors — the demo must never 500 on copy).

type AICopy struct {
	ClipID   uint64 `json:"clip_id"`
	Title    string `json:"title"`
	Hashtags string `json:"hashtags"`
}

var aiJSONRe = regexp.MustCompile(`\[[\s\S]*\]`)

func (h *Handler) aiConfigured() bool {
	return h.Cfg.AI.Endpoint != "" && h.Cfg.AI.APIKey != "" && h.Cfg.AI.Model != ""
}

// aiChat makes one chat-completions call and returns the raw content.
func (h *Handler) aiChat(prompt string) (string, error) {
	body, _ := json.Marshal(map[string]interface{}{
		"model":       h.Cfg.AI.Model,
		"messages":    []map[string]string{{"role": "user", "content": prompt}},
		"temperature": 0.7,
	})
	req, err := http.NewRequest("POST", strings.TrimRight(h.Cfg.AI.Endpoint, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.Cfg.AI.APIKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", err
	}
	if len(r.Choices) == 0 {
		return "", fmt.Errorf("empty choices")
	}
	return r.Choices[0].Message.Content, nil
}

// aiGenerate returns one copy row per clip (index-aligned). Callers decide
// the fallback when err != nil.
func (h *Handler) aiGenerate(brief string, clips []model.TikTokClip) ([]AICopy, error) {
	if !h.aiConfigured() {
		return nil, fmt.Errorf("ai not configured")
	}
	var sb strings.Builder
	sb.WriteString("为以下短视频素材各生成一条抖音发布标题(15-30 字,有钩子)和话题标签(3-5 个,空格分隔,不带#)。\n")
	sb.WriteString("业务简介:" + brief + "\n素材:\n")
	for i, cl := range clips {
		fmt.Fprintf(&sb, "%d. %s\n", i+1, cl.Title)
	}
	sb.WriteString(`只输出 JSON 数组:[{"title":"...","hashtags":"..."}],数量与素材一致,不要其他文字。`)
	content, err := h.aiChat(sb.String())
	if err != nil {
		return nil, err
	}
	m := aiJSONRe.FindString(content)
	if m == "" {
		return nil, fmt.Errorf("no JSON array in reply")
	}
	var outs []struct {
		Title    string `json:"title"`
		Hashtags string `json:"hashtags"`
	}
	if err := json.Unmarshal([]byte(m), &outs); err != nil {
		return nil, err
	}
	if len(outs) != len(clips) {
		return nil, fmt.Errorf("expected %d items, got %d", len(clips), len(outs))
	}
	out := make([]AICopy, 0, len(clips))
	for i := range clips {
		out = append(out, AICopy{ClipID: clips[i].ID, Title: truncStr(outs[i].Title, 255), Hashtags: truncStr(outs[i].Hashtags, 255)})
	}
	return out, nil
}

// aiJSONLines asks the model for N plain caption strings (promo captions).
func (h *Handler) aiJSONLines(brief string, n int) ([]string, error) {
	if !h.aiConfigured() {
		return nil, fmt.Errorf("ai not configured")
	}
	prompt := fmt.Sprintf("为一个商家生成 %d 条短视频宣传字幕,每条 14 字以内,口语化、有钩子、不重复。业务简介:%s。只输出 JSON 字符串数组(共 %d 条),不要其他文字。", n, truncStr(brief, 300), n)
	content, err := h.aiChat(prompt)
	if err != nil {
		return nil, err
	}
	m := aiJSONRe.FindString(content)
	if m == "" {
		return nil, fmt.Errorf("no JSON array in reply")
	}
	var lines []string
	if err := json.Unmarshal([]byte(m), &lines); err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("empty captions")
	}
	for i := range lines {
		lines[i] = truncStr(lines[i], 42)
	}
	return lines, nil
}

// ---------- rule fallback (zero-key mode) ----------

var aiHookTemplates = []string{
	"这条视频,刷到就是缘分",
	"3 秒看完,直接讲重点",
	"同行不会告诉你的事",
	"看完这条,少走三年弯路",
	"老板们都在偷偷用的方法",
	"别刷走,就一句话",
}

func aiRuleCopy(brief string, clips []model.TikTokClip) []AICopy {
	briefLine := truncStr(strings.TrimSpace(brief), 40)
	out := make([]AICopy, 0, len(clips))
	for i, cl := range clips {
		hook := aiHookTemplates[(int(cl.ID)+i)%len(aiHookTemplates)]
		title := truncStr(fmt.Sprintf("%s|%s", hook, briefLine), 55)
		out = append(out, AICopy{ClipID: cl.ID, Title: title, Hashtags: "短视频 获客 干货 同城"})
	}
	return out
}

func aiRuleLines(brief string, n int) []string {
	out := []string{aiHookTemplates[n%len(aiHookTemplates)]}
	body := strings.Split(truncStr(strings.TrimSpace(brief), 90), "")
	// 中文粗切:每 ~18 字一行,最多补满 n 行
	line, lines := "", []string{}
	for _, r := range body {
		line += string(r)
		if len([]rune(line)) >= 18 {
			lines = append(lines, line)
			line = ""
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	out = append(out, lines...)
	for len(out) < n {
		out = append(out, "专注 · 专业 · 靠谱")
	}
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// ---------- API ----------

// POST /api/tk/ai-copy {brief, clip_ids: []} → {mode, copies: [{clip_id, title, hashtags}]}
func (h *Handler) TKUserAICopy(c *gin.Context) {
	u := h.tkUser(c)
	var p struct {
		Brief   string   `json:"brief"`
		ClipIDs []uint64 `json:"clip_ids" binding:"required"`
	}
	if err := c.ShouldBindJSON(&p); err != nil || len(p.ClipIDs) == 0 {
		fail(c, http.StatusBadRequest, "clip_ids required")
		return
	}
	var clips []model.TikTokClip
	h.DB.Where("id IN ? AND tenant_id = ? AND user_id = ?", p.ClipIDs, h.tID(c), u.ID).Find(&clips)
	if len(clips) == 0 {
		failBiz(c, 7311, "no clips")
		return
	}
	copies, err := h.aiGenerate(p.Brief, clips)
	mode := "ai"
	if err != nil {
		copies = aiRuleCopy(p.Brief, clips)
		mode = "rule"
	}
	ok(c, gin.H{"mode": mode, "copies": copies})
}