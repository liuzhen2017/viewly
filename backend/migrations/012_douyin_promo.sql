-- 012: douyin platform leg + promo video generator + generic slice source.
-- tiktok_accounts/clips/posts stay the platform-agnostic pool; every new row
-- gets an explicit platform so providers can diverge later.

ALTER TABLE tiktok_accounts
  ADD COLUMN platform VARCHAR(16) NOT NULL DEFAULT 'tiktok' AFTER user_id,
  ADD KEY idx_platform (platform);

ALTER TABLE tk_auth_states
  ADD COLUMN platform VARCHAR(16) NOT NULL DEFAULT 'tiktok' AFTER kind;

ALTER TABLE tk_tasks
  ADD COLUMN platform VARCHAR(16) NOT NULL DEFAULT 'tiktok';

ALTER TABLE tiktok_posts
  ADD COLUMN platform VARCHAR(16) NOT NULL DEFAULT 'tiktok' AFTER user_id;

-- slice jobs: episode_id = 0 → generic uploaded source (source_url)
ALTER TABLE tk_slice_jobs
  ADD COLUMN source_url VARCHAR(500) NOT NULL DEFAULT '' AFTER episode_id,
  ADD COLUMN source_title VARCHAR(255) NOT NULL DEFAULT '' AFTER source_url;

-- 宣传片生成任务: photos + 一句话 → 15-30s vertical promo video (template
-- synthesis via ffmpeg) → straight into the owner's clip library.
CREATE TABLE IF NOT EXISTS tk_promo_jobs (
  id BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  tenant_id BIGINT UNSIGNED NOT NULL,
  user_id BIGINT UNSIGNED NOT NULL,
  template VARCHAR(32) NOT NULL DEFAULT 'flyer',
  brief VARCHAR(500) NOT NULL DEFAULT '',
  contact VARCHAR(255) NOT NULL DEFAULT '',
  title VARCHAR(255) NOT NULL DEFAULT '',
  photos VARCHAR(2000) NOT NULL DEFAULT '',
  status VARCHAR(20) NOT NULL DEFAULT 'queued',
  error VARCHAR(500) NOT NULL DEFAULT '',
  output_clip_id BIGINT UNSIGNED NOT NULL DEFAULT 0,
  duration_sec INT NOT NULL DEFAULT 0,
  script VARCHAR(2000) NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
  KEY idx_user (tenant_id, user_id)
);