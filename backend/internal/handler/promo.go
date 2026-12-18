package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/gin-gonic/gin"

	"viewly/internal/model"
)

// 宣传片生成器 — photos + 一句话业务描述 → vertical promo/name-card video
// (1080x1920) via ffmpeg template synthesis; the output lands straight in the
// owner's clip library, ready for the publish matrix.
//
// v1 pipeline: photo slides (scale+crop, fade in/out) → concat → black
// closing slide carrying the contact card. Captions render through ASS
// subtitles — libass picks the CJK font via fontconfig, which sidesteps the
// drawtext/tofu trap entirely; fonts-noto-cjk must be installed on the host.
// Audio optional via promo.bgm_path (licensed music only — Douyin strikes
// on commercial-music clips); default is silent.

var (
	promoMu      sync.Mutex
	promoRunning bool
)

func kickPromo(h *Handler) { go runPromo(h) }

func runPromo(h *Handler) {
	promoMu.Lock()
	if promoRunning {
		promoMu.Unlock()
		return
	}
	promoRunning = true
	promoMu.Unlock()
	defer func() { promoMu.Lock(); promoRunning = false; promoMu.Unlock() }()

	for {
		var job model.TKPromoJob
		err := h.DB.Where("status = ?", "queued").Order("id ASC").First(&job).Error
		if err != nil {
			return // queue drained
		}
		h.processPromoJob(&job)
	}
}

func (h *Handler) processPromoJob(j *model.TKPromoJob) {
	failJob := func(format string, args ...interface{}) {
		h.DB.Model(j).Updates(map[string]interface{}{
			"status": "failed", "error": truncStr(fmt.Sprintf(format, args...), 490)})
		log.Printf("[promo] job %d failed: %s", j.ID, fmt.Sprintf(format, args...))
	}
	h.DB.Model(j).Update("status", "running")

	var photos []string
	err := json.Unmarshal([]byte(j.Photos), &photos)
	if err != nil || len(photos) == 0 {
		failJob("photos empty or invalid")
		return
	}
	if len(photos) > 12 {
		photos = photos[:12]
	}

	photoSec := h.Cfg.Promo.PhotoSec
	if photoSec < 1 {
		photoSec = 1
	}
	if photoSec > 8 {
		photoSec = 8
	}
	endSec := 4

	lines := h.promoScript(j, len(photos))
	card := make([]string, 0, 3)
	if strings.TrimSpace(j.Title) != "" {
		card = append(card, strings.TrimSpace(j.Title))
	}
	if strings.TrimSpace(j.Contact) != "" {
		card = append(card, strings.TrimSpace(j.Contact))
	}
	card = append(card, "私信 / 评论区 详聊")

	tmp, err := os.MkdirTemp(h.Cfg.FFmpeg.TmpDir, "promo-*")
	if err != nil {
		failJob("temp dir: %v", err)
		return
	}
	defer os.RemoveAll(tmp)

	// download photos (raw bytes; ffmpeg sniffs the format)
	paths := make([]string, 0, len(photos))
	for i, u := range photos {
		p := filepath.Join(tmp, fmt.Sprintf("ph-%02d", i))
		if err := dlFile(u, p); err != nil {
			failJob("download photo %d: %v", i+1, err)
			return
		}
		paths = append(paths, p)
	}

	ass := filepath.Join(tmp, "cap.ass")
	if err := writePromoASS(ass, lines, card, len(paths), photoSec, endSec, h.Cfg.Promo.FontName); err != nil {
		failJob("ass: %v", err)
		return
	}
	out := filepath.Join(tmp, "out.mp4")
	total := len(paths)*photoSec + endSec
	args := buildPromoArgs(paths, ass, out, photoSec, endSec, h.Cfg.Promo.BGMPath)
	cmd := exec.Command(h.Cfg.FFmpeg.Path, args...)
	o, err := cmd.CombinedOutput()
	if err != nil {
		failJob("ffmpeg: %v %s", err, truncStr(string(o), 300))
		return
	}
	st, err := os.Stat(out)
	if err != nil || st.Size() < 1024 {
		failJob("ffmpeg produced no output")
		return
	}

	// upload → clip library (same key scheme as the slicer)
	key := fmt.Sprintf("videos/%s/promo-%s.mp4", time.Now().UTC().Format("200601"), randHex(8))
	ctx, cancel := context.WithTimeout(context.Background(), 15*60*time.Second)
	defer cancel()
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(h.Cfg.AWS.Region))
	if err != nil {
		failJob("aws config: %v", err)
		return
	}
	of, err := os.Open(out)
	if err != nil {
		failJob("open output: %v", err)
		return
	}
	_, err = s3.NewFromConfig(awsCfg).PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(h.Cfg.AWS.Bucket), Key: aws.String(key),
		Body: of, ContentType: aws.String("video/mp4"),
	})
	of.Close()
	if err != nil {
		failJob("upload: %v", err)
		return
	}

	title := strings.TrimSpace(j.Title)
	if title == "" {
		title = "宣传片-" + time.Now().UTC().Format("0102-150405")
	}
	uid := j.UserID
	clip := model.TikTokClip{
		TenantID: j.TenantID, UserID: &uid,
		Title: title,
		VideoURL: strings.TrimRight(h.Cfg.AWS.CDNBase, "/") + "/" + key,
		SizeBytes: st.Size(), DurationSec: total,
	}
	if err := h.DB.Create(&clip).Error; err != nil {
		failJob("save clip: %v", err)
		return
	}
	scriptJSON, _ := json.Marshal(lines)
	h.DB.Model(j).Updates(map[string]interface{}{
		"status": "done", "error": "", "output_clip_id": clip.ID,
		"duration_sec": total, "script": truncStr(string(scriptJSON), 1900)})
	log.Printf("[promo] job %d done → clip %d (%ds)", j.ID, clip.ID, total)
}

// promoScript returns one caption line per photo slide. AI when configured,
// deterministic rules otherwise — the demo must work with zero keys.
func (h *Handler) promoScript(j *model.TKPromoJob, photoCount int) []string {
	if h.aiConfigured() {
		lines, err := h.aiJSONLines(j.Brief, photoCount)
		if err == nil && len(lines) >= 1 {
			return lines
		}
		log.Printf("[promo] job %d ai captions failed (%v) — rule fallback", j.ID, err)
	}
	return aiRuleLines(j.Brief, photoCount)
}

// ---------- ASS captions ----------

func assTime(sec float64) string {
	if sec < 0 {
		sec = 0
	}
	h := int(sec) / 3600
	m := (int(sec) % 3600) / 60
	s := int(sec) % 60
	return fmt.Sprintf("%d:%02d:%02d.%02d", h, m, s, int(sec*100)%100)
}

// assText escapes characters that would break the ASS event fields.
func assText(s string) string {
	r := strings.NewReplacer("\\", "\\\\", "\n", "\\N", ",", "\\,", "{", "(", "}", ")", ";", "\\;")
	return r.Replace(s)
}

// writePromoASS renders the caption events: one Cap line per photo slide
// (bottom third) and a centered Card block on the black closing slide.
func writePromoASS(path string, lines, card []string, photoCount, photoSec, endSec int, font string) error {
	var b strings.Builder
	b.WriteString("[Script Info]\nScriptType: v4.00+\nPlayResX: 1080\nPlayResY: 1920\nWrapStyle: 2\nScaledBorderAndShadow: yes\n\n")
	b.WriteString("[V4+ Styles]\nFormat: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, Encoding\n")
	fmt.Fprintf(&b, "Style: Cap,%s,68,&H00FFFFFF,&H00FFFFFF,&H00101010,&H96000000,-1,0,0,0,100,100,0,0,1\n", font)
	fmt.Fprintf(&b, "Style: Card,%s,76,&H00FFFFFF,&H00FFFFFF,&H00101010,&H96000000,-1,0,0,0,100,100,0,0,1\n", font)
	b.WriteString("\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\n")
	for i, ln := range lines {
		start := float64(i)*float64(photoSec) + 0.25
		end := float64(i+1)*float64(photoSec) - 0.25
		fmt.Fprintf(&b, "Dialogue: 0,%s,%s,Cap,,0,0,0,,{\\fad(200,200)}%s\n", assTime(start), assTime(end), assText(ln))
	}
	// closing card: title \N contact \N cta, centered, on the black slide
	es := float64(photoCount * photoSec)
	ee := es + float64(endSec)
	cardText := strings.Join(func() []string {
		out := make([]string, 0, len(card))
		for _, cl := range card {
			out = append(out, assText(cl))
		}
		return out
	}(), "\\N")
	fmt.Fprintf(&b, "Dialogue: 0,%s,%s,Card,,0,0,0,,{\\an5\\fad(300,300)}%s\n", assTime(es+0.4), assTime(ee-0.3), cardText)
	return os.WriteFile(path, []byte(b.String()), 0644)
}

// ---------- ffmpeg invocation ----------

// filterPathEscape escapes a filename for use inside a filter_complex arg:
// filter-arg parsing treats \ , : specially and quote-aware parsers want \'.
func filterPathEscape(p string) string {
	r := strings.NewReplacer("\\", "\\\\", ":", "\\:", ",", "\\,", "'", "\\'")
	return r.Replace(p)
}

// buildPromoArgs assembles the ffmpeg argv: still-image photo inputs (fade
// in/out each), a black closing slide, concat → ASS subtitles → h264.
func buildPromoArgs(paths []string, ass, out string, photoSec, endSec int, bgm string) []string {
	args := []string{"-nostdin", "-y", "-loglevel", "error"}
	for _, p := range paths {
		args = append(args, "-loop", "1", "-framerate", "25", "-t", strconv.Itoa(photoSec), "-i", p)
	}
	// black closing slide
	args = append(args, "-f", "lavfi", "-t", strconv.Itoa(endSec), "-i", "color=c=black:s=1080x1920:r=25")
	hasBGM := bgm != ""
	if hasBGM {
		args = append(args, "-stream_loop", "-1", "-i", bgm)
	}
	n := len(paths)
	total := n + 1 // photos + black
	totalDur := float64(n*photoSec + endSec)

	var fc strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&fc, "[%d:v]scale=1080:1920:force_original_aspect_ratio=increase,crop=1080:1920,setsar=1,fps=25,format=yuv420p,fade=t=in:st=0:d=0.45,fade=t=out:st=%.2f:d=0.45[v%d];", i, float64(photoSec)-0.45, i)
	}
	fmt.Fprintf(&fc, "[%d:v]format=yuv420p[v%d];", n, n)
	for i := 0; i < total; i++ {
		fmt.Fprintf(&fc, "[v%d]", i)
	}
	fmt.Fprintf(&fc, "concat=n=%d:v=1:a=0[vcat];", total)
	if hasBGM {
		ai := n + 1 // audio input index
		fmt.Fprintf(&fc, "[%d:a]atrim=0:%.2f,afade=t=out:st=%.2f:d=0.8,aformat=sample_rates=44100:channel_layouts=stereo[aout];", ai, totalDur, totalDur-0.8)
		fmt.Fprintf(&fc, "[vcat]subtitles=filename='%s'[vout]", filterPathEscape(ass))
		args = append(args, "-filter_complex", fc.String(), "-map", "[vout]", "-map", "[aout]")
	} else {
		fmt.Fprintf(&fc, "[vcat]subtitles=filename='%s'[vout]", filterPathEscape(ass))
		args = append(args, "-filter_complex", fc.String(), "-map", "[vout]")
	}
	if hasBGM {
		args = append(args, "-c:a", "aac", "-b:a", "128k", "-shortest")
	}
	args = append(args, "-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-pix_fmt", "yuv420p", "-movflags", "+faststart", out)
	return args
}

func dlFile(u, dst string) error {
	resp, err := http.Get(u)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(f, resp.Body)
	return err
}

// ---------- API ----------

var promoTemplates = map[string]bool{"flyer": true, "drone": true}

func validPromoTemplate(t string) string {
	if promoTemplates[t] {
		return t
	}
	return "flyer"
}

// POST /api/tk/promos {template, brief, contact, title, photos: [urls]}
func (h *Handler) TKUserPromoCreate(c *gin.Context) {
	u := h.tkUser(c)
	var p struct {
		Template string   `json:"template"`
		Brief    string   `json:"brief" binding:"required"`
		Contact  string   `json:"contact"`
		Title    string   `json:"title"`
		Photos   []string `json:"photos" binding:"required"`
	}
	err := c.ShouldBindJSON(&p)
	if err != nil || strings.TrimSpace(p.Brief) == "" || len(p.Photos) == 0 {
		fail(c, http.StatusBadRequest, "brief and photos required")
		return
	}
	if len(p.Photos) > 12 {
		p.Photos = p.Photos[:12]
	}
	for _, pu := range p.Photos {
		if !strings.HasPrefix(pu, "http://") && !strings.HasPrefix(pu, "https://") {
			fail(c, http.StatusBadRequest, "photo urls must be http(s)")
			return
		}
	}
	photos, _ := json.Marshal(p.Photos)
	job := model.TKPromoJob{
		TenantID: h.tID(c), UserID: u.ID,
		Template: validPromoTemplate(p.Template),
		Brief:    truncStr(strings.TrimSpace(p.Brief), 500),
		Contact:  truncStr(strings.TrimSpace(p.Contact), 255),
		Title:     truncStr(strings.TrimSpace(p.Title), 255),
		Photos:   string(photos), Status: "queued",
	}
	if err := h.DB.Create(&job).Error; err != nil {
		fail(c, http.StatusInternalServerError, "create promo failed")
		return
	}
	kickPromo(h)
	ok(c, job)
}

// GET /api/tk/promos
func (h *Handler) TKUserPromos(c *gin.Context) {
	u := h.tkUser(c)
	var jobs []model.TKPromoJob
	h.DB.Where("tenant_id = ? AND user_id = ?", h.tID(c), u.ID).Order("id DESC").Limit(50).Find(&jobs)
	ok(c, jobs)
}