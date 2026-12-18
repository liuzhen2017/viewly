package handler

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm/clause"

	"viewly/internal/model"
)

// Douyin (抖音) provider — the domestic matrix leg. Same ByteDance
// open-platform family as TikTok, but its own endpoints and response
// envelopes (docs pinned 2026-12-18):
//
//	authorize:  https://open.douyin.com/platform/oauth/connect?client_key&response_type=code&scope&redirect_uri&state
//	token:      POST /oauth/access_token/   (FORM: client_key, client_secret, code, grant_type=authorization_code)
//	refresh:    POST /oauth/refresh_token/ (FORM: grant_type=refresh_token)
//	userinfo:   GET  /oauth/userinfo/?access_token=&open_id=
//	publish:    POST /api/douyin/v1/video/upload_video/ (multipart field "video", ?open_id=, access-token header)
//	            POST /api/douyin/v1/video/create_video/ (JSON: video_id, text, private_status)
//
// API facts worth remembering: the code is single-use and valid ~10 min;
// access_token ~15d, refresh_token ~30d; create_video text ≤1000 chars
// (标题+话题); ≤75 videos per user per app per day; video ≤15 min; created
// videos go through Douyin's own audit (visible-to-self during review).
// private_status: 0 everyone / 1 self / 2 friends — our privacy_level maps
// PUBLIC_TO_EVERYONE→0, SELF_ONLY→1, MUTUAL_FOLLOW→2.
// TODO once real creds exist: verify the upload_video multipart field name
// and the create_video audit-state polling (video.list) against a live app.

const (
	dyAuthorizeURL = "https://open.douyin.com/platform/oauth/connect"
	dyAPIBase      = "https://open.douyin.com"
	dyScopes       = "user_info,video.create,video.list"
)

// dyPrivacyLevels: privacy_level values allowed for douyin posts. Douyin has
// no follower-only level — FOLLOWER_OF_CREATOR is rejected for that leg.
var dyPrivacyLevels = map[string]int{
	"PUBLIC_TO_EVERYONE": 0, "SELF_ONLY": 1, "MUTUAL_FOLLOW": 2,
}

// ---------- OAuth ----------

func (h *Handler) dyAuthorizeLink(state string) string {
	q := url.Values{
		"client_key":    {h.Cfg.Douyin.ClientKey},
		"scope":         {dyScopes},
		"response_type": {"code"},
		"redirect_uri":  {h.Cfg.Douyin.RedirectURL},
		"state":         {state},
	}
	return dyAuthorizeURL + "?" + q.Encode()
}

type dyTokenResp struct {
	AccessToken      string `json:"access_token"`
	ExpiresIn        int64  `json:"expires_in"`
	OpenID           string `json:"open_id"`
	RefreshToken     string `json:"refresh_token"`
	RefreshExpiresIn int64  `json:"refresh_expires_in"`
	Scope            string `json:"scope"`
	ErrorCode        int    `json:"error_code"`
	Description      string `json:"description"`
}

// dyPostForm posts FORM bodies to the /oauth/* endpoints; responses wrap the
// payload in {"data":{...},"message":"success"} and errors surface through
// data.error_code / message (HTTP is 200 even on failures).
func (h *Handler) dyPostForm(endpoint string, form url.Values) (*dyTokenResp, error) {
	req, _ := http.NewRequest("POST", dyAPIBase+"/oauth/"+endpoint, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var r struct {
		Data    dyTokenResp `json:"data"`
		Message string      `json:"message"`
	}
	json.NewDecoder(resp.Body).Decode(&r)
	if r.Data.AccessToken == "" {
		msg := r.Message
		if msg == "" {
			msg = r.Data.Description
		}
		return nil, fmt.Errorf("%s: %s (code %d)", endpoint, msg, r.Data.ErrorCode)
	}
	return &r.Data, nil
}

func (h *Handler) dyExchange(code string) (*dyTokenResp, error) {
	return h.dyPostForm("access_token/", url.Values{
		"client_key":    {h.Cfg.Douyin.ClientKey},
		"client_secret": {h.Cfg.Douyin.ClientSecret},
		"code":          {code},
		"grant_type":    {"authorization_code"},
	})
}

func (h *Handler) dyRefresh(acc *model.TikTokAccount) error {
	tr, err := h.dyPostForm("refresh_token/", url.Values{
		"client_key":     {h.Cfg.Douyin.ClientKey},
		"client_secret":  {h.Cfg.Douyin.ClientSecret},
		"grant_type":     {"refresh_token"},
		"refresh_token":  {acc.RefreshToken},
	})
	if err != nil {
		acc.Status = 0 // token chain broken — needs reconnect
		h.DB.Model(acc).Updates(map[string]interface{}{"status": 0, "access_token": "", "refresh_token": ""})
		return fmt.Errorf("refresh failed: %v", err)
	}
	now := time.Now().UTC()
	acc.AccessToken = tr.AccessToken
	if tr.RefreshToken != "" {
		acc.RefreshToken = tr.RefreshToken
	}
	acc.AccessExpiresAt = now.Add(time.Duration(tr.ExpiresIn) * time.Second)
	if tr.RefreshExpiresIn > 0 {
		acc.RefreshExpiresAt = now.Add(time.Duration(tr.RefreshExpiresIn) * time.Second)
	}
	h.DB.Model(acc).Updates(map[string]interface{}{
		"access_token": acc.AccessToken, "refresh_token": acc.RefreshToken,
		"access_expires_at": acc.AccessExpiresAt, "refresh_expires_at": acc.RefreshExpiresAt, "status": 1,
	})
	return nil
}

func (h *Handler) dyAccessToken(acc *model.TikTokAccount) (string, error) {
	if acc.Status == 0 {
		return "", fmt.Errorf("account disconnected — reconnect required")
	}
	// douyin tokens are shorter-lived (~15d) — refresh with a wider margin
	if time.Now().UTC().Add(24 * time.Hour).After(acc.AccessExpiresAt) {
		if err := h.dyRefresh(acc); err != nil {
			return "", err
		}
	}
	return acc.AccessToken, nil
}

func (h *Handler) dyUserInfo(token, openID string) (struct {
	OpenID   string `json:"open_id"`
	Nickname string `json:"nickname"`
	Avatar   string `json:"avatar"`
}, error) {
	var out struct {
		OpenID   string `json:"open_id"`
		Nickname string `json:"nickname"`
		Avatar   string `json:"avatar"`
	}
	q := url.Values{"access_token": {token}, "open_id": {openID}}
	resp, err := http.Get(dyAPIBase + "/oauth/userinfo/?" + q.Encode())
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	var r struct {
		Data struct {
			OpenID   string `json:"open_id"`
			Nickname string `json:"nickname"`
			Avatar   string `json:"avatar"`
		} `json:"data"`
		Message string `json:"message"`
	}
	json.NewDecoder(resp.Body).Decode(&r)
	if r.Data.OpenID == "" {
		return out, fmt.Errorf("userinfo: %s", r.Message)
	}
	return r.Data, nil
}

// GET/HEAD /api/douyin/callback (public — Douyin OAuth redirects here).
// Mirrors TikTokCallback: bare GET answers 200 (URL-property checkers), the
// code path resolves the state, exchanges tokens, upserts the account with
// platform=douyin and sends the user back to the studio accounts page.
func (h *Handler) DouyinCallback(c *gin.Context) {
	code := c.Query("code")
	state := c.Query("state")
	studioBack := strings.TrimRight(h.Cfg.TikTok.StudioBase, "/") + "/#/accounts"
	if code == "" {
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(`<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"><title>FoxDrama × 抖音</title></head><body style="font-family:system-ui;max-width:640px;margin:60px auto;padding:0 20px;color:#222"><h3>FoxDrama — 抖音授权回调</h3><p>用户在 FoxDrama 工作台连接抖音账号后,抖音会把授权结果回传到这个地址。请从工作台(studio.likeviewly.com)发起连接。</p></body></html>`))
		return
	}

	var st model.TKAuthState
	h.DB.Where("state = ?", state).First(&st)
	if st.ID == 0 || st.Platform != "douyin" {
		c.Redirect(http.StatusFound, studioBack+"?err=bad_state")
		return
	}
	if st.ExpiresAt.Before(time.Now().UTC()) || (st.Kind == "user" && st.UsedAt != nil) {
		c.Redirect(http.StatusFound, studioBack+"?err=state_expired")
		return
	}

	tok, err := h.dyExchange(code)
	if err != nil {
		c.Redirect(http.StatusFound, studioBack+"?err="+url.QueryEscape(err.Error()))
		return
	}
	info, err := h.dyUserInfo(tok.AccessToken, tok.OpenID)
	if err != nil {
		info = struct {
			OpenID   string `json:"open_id"`
			Nickname string `json:"nickname"`
			Avatar   string `json:"avatar"`
		}{OpenID: tok.OpenID}
	}
	now := time.Now().UTC()
	uid := st.OwnerUserID
	acc := model.TikTokAccount{
		TenantID: st.TenantID, UserID: &uid, Platform: "douyin",
		OpenID: info.OpenID, DisplayName: info.Nickname, Avatar: info.Avatar,
		AccessToken: tok.AccessToken, RefreshToken: tok.RefreshToken,
		AccessExpiresAt:  now.Add(time.Duration(tok.ExpiresIn) * time.Second),
		RefreshExpiresAt: now.Add(time.Duration(tok.RefreshExpiresIn) * time.Second),
		Scope: tok.Scope, Status: 1,
	}
	err = h.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "tenant_id"}, {Name: "open_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"platform", "user_id", "display_name", "avatar", "access_token", "refresh_token",
			"access_expires_at", "refresh_expires_at", "scope", "status"}),
	}).Create(&acc).Error
	if err != nil {
		c.Redirect(http.StatusFound, studioBack+"?err=save_failed")
		return
	}

	// mark the state used (links stay shareable until expiry, direct
	// connects are single-use)
	updates := map[string]interface{}{
		"use_count": st.UseCount + 1, "used_by_open_id": info.OpenID, "used_by_name": info.Nickname,
	}
	if st.UsedAt == nil {
		updates["used_at"] = now
	}
	h.DB.Model(&st).Updates(updates)
	c.Redirect(http.StatusFound, studioBack+"?connected=1&platform=douyin")
}

// ---------- publish (upload_video + create_video) ----------

func (h *Handler) processPostDouyin(p *model.TikTokPost, acc *model.TikTokAccount, clip *model.TikTokClip) {
	failPost := func(format string, args ...interface{}) {
		h.DB.Model(p).Updates(map[string]interface{}{
			"status": "failed", "error": truncStr(fmt.Sprintf(format, args...), 490)})
	}
	tok, err := h.dyAccessToken(acc)
	if err != nil {
		failPost("%v", err)
		return
	}

	// download the clip (douyin wants a real file upload, not a URL)
	tmp, err := os.CreateTemp("", "dy-clip-*.mp4")
	if err != nil {
		failPost("temp file: %v", err)
		return
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	defer tmp.Close()
	dl, err := http.Get(clip.VideoURL)
	if err != nil {
		failPost("download clip: %v", err)
		return
	}
	if dl.StatusCode != http.StatusOK {
		dl.Body.Close()
		failPost("download clip: HTTP %d", dl.StatusCode)
		return
	}
	size, err := io.Copy(tmp, dl.Body)
	_ = size // douyin upload carries its own Content-Length; size kept for logs
	dl.Body.Close()
	if err != nil {
		failPost("download clip: %v", err)
		return
	}
	if _, err := tmp.Seek(0, 0); err != nil {
		failPost("seek: %v", err)
		return
	}

	h.DB.Model(p).Update("status", "uploading")

	// step 1: upload_video — multipart with a "video" file part; the
	// response carries the encrypted video_id that create_video consumes.
	// Written to a temp multipart file so Content-Length is exact (some
	// gateways reject chunked uploads).
	mf, err := os.CreateTemp("", "dy-multipart-*")
	if err != nil {
		failPost("multipart temp: %v", err)
		return
	}
	mfPath := mf.Name()
	defer os.Remove(mfPath)
	mw := multipart.NewWriter(mf)
	fw, err := mw.CreateFormFile("video", "clip.mp4")
	if err == nil {
		_, err = io.Copy(fw, tmp)
	}
	mw.Close()
	mf.Close()
	if err != nil {
		failPost("multipart: %v", err)
		return
	}
	stM, err := os.Stat(mfPath)
	if err != nil {
		failPost("multipart stat: %v", err)
		return
	}
	mff, err := os.Open(mfPath)
	if err != nil {
		failPost("multipart open: %v", err)
		return
	}
	defer mff.Close()
	req, _ := http.NewRequest("POST", dyAPIBase+"/api/douyin/v1/video/upload_video/?open_id="+url.QueryEscape(acc.OpenID), mff)
	req.ContentLength = stM.Size()
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("access-token", tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		failPost("upload_video: %v", err)
		return
	}
	var ur struct {
		Extra struct {
			ErrorCode int    `json:"error_code"`
			LogID      string `json:"logid"`
		} `json:"extra"`
		Data struct {
			VideoID    string `json:"video_id"`
			ErrorCode  int    `json:"error_code"`
			Description string `json:"description"`
		} `json:"data"`
	}
	json.NewDecoder(resp.Body).Decode(&ur)
	resp.Body.Close()
	if ur.Data.VideoID == "" {
		failPost("upload_video: %s (code %d, logid %s)", ur.Data.Description, ur.Data.ErrorCode, ur.Extra.LogID)
		return
	}

	// step 2: create_video — text = 标题 + 话题 tags (≤1000 chars total)
	title := p.Title
	if len(title) > 900 {
		title = title[:900]
	}
	priv := dyPrivacyLevels["SELF_ONLY"]
	if v, ok := dyPrivacyLevels[p.PrivacyLevel]; ok {
		priv = v
	}
	body, _ := json.Marshal(map[string]interface{}{
		"video_id":      ur.Data.VideoID,
		"text":           title,
		"private_status": priv,
	})
	req, _ = http.NewRequest("POST", dyAPIBase+"/api/douyin/v1/video/create_video/?open_id="+url.QueryEscape(acc.OpenID), strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("access-token", tok)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		failPost("create_video: %v", err)
		return
	}
	var cr struct {
		Extra struct {
			ErrorCode int    `json:"error_code"`
			LogID      string `json:"logid"`
		} `json:"extra"`
		Data struct {
			ItemID      string `json:"item_id"`
			ErrorCode   int    `json:"error_code"`
			Description string `json:"description"`
		} `json:"data"`
	}
	json.NewDecoder(resp.Body).Decode(&cr)
	resp.Body.Close()
	if cr.Data.ItemID == "" {
		failPost("create_video: %s (code %d, logid %s)", cr.Data.Description, cr.Data.ErrorCode, cr.Extra.LogID)
		return
	}

	// Douyin audits created videos asynchronously (visible-to-self during
	// review). For v1 the API succeeding = delivered/published; humans verify
	// the actual state in the app (the studio 对账 flow covers it).
	final := "published"
	if p.PrivacyLevel == "SELF_ONLY" {
		final = "delivered"
	}
	h.DB.Model(p).Updates(map[string]interface{}{"status": final, "publish_id": cr.Data.ItemID, "error": ""})
	h.DB.Model(&model.TikTokClip{ID: clip.ID}).Update("used_at", time.Now().UTC())
	log.Printf("[douyin] post %d created (item_id=%s)", p.ID, cr.Data.ItemID)
}

// POST /api/tk/mock-connect {name} — demo-only shortcut (douyin.mock && no
// client_key): creates a fake connected douyin account so the whole studio
// flow can be shown before the open-platform app/creds exist.
func (h *Handler) TKUserMockConnect(c *gin.Context) {
	u := h.tkUser(c)
	if !(h.Cfg.Douyin.Mock && h.Cfg.Douyin.ClientKey == "") {
		fail(c, http.StatusForbidden, "mock connect disabled")
		return
	}
	var p struct {
		Name string `json:"name"`
	}
	c.ShouldBindJSON(&p)
	if strings.TrimSpace(p.Name) == "" {
		p.Name = "演示账号" + time.Now().UTC().Format("0102")
	}
	uid := u.ID
	now := time.Now().UTC()
	acc := model.TikTokAccount{
		TenantID: h.tID(c), UserID: &uid, Platform: "douyin",
		OpenID: "mock-" + randHex(12), DisplayName: truncStr(p.Name, 60),
		AccessToken: "mock", RefreshToken: "mock",
		AccessExpiresAt:  now.Add(15 * 24 * time.Hour),
		RefreshExpiresAt: now.Add(29 * 24 * time.Hour),
		Scope: dyScopes, Status: 1,
	}
	if err := h.DB.Create(&acc).Error; err != nil {
		fail(c, http.StatusInternalServerError, "create failed")
		return
	}
	kickTTPublisher(h)
	ok(c, acc)
}