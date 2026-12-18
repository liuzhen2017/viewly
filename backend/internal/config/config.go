package config

import (
	"os"

	"github.com/spf13/viper"
)

type Config struct {
	Server struct {
		Port      int    `mapstructure:"port"`
		JWTSecret string `mapstructure:"jwt_secret"`
		MockPay   bool   `mapstructure:"mock_pay"`
	} `mapstructure:"server"`

	MySQL struct {
		Host     string `mapstructure:"host"`
		Port     int    `mapstructure:"port"`
		User     string `mapstructure:"user"`
		Password string `mapstructure:"password"`
		Database string `mapstructure:"database"`
	} `mapstructure:"mysql"`

	App struct {
		Timezone       string `mapstructure:"timezone"`
		SignupBonus    int64  `mapstructure:"signup_bonus"`
		CheckinRewards []int  `mapstructure:"checkin_rewards"`
	} `mapstructure:"app"`

	AWS struct {
		Region  string `mapstructure:"region"`
		Bucket  string `mapstructure:"bucket"`
		CDNBase string `mapstructure:"cdn_base"`
	} `mapstructure:"aws"`

	TikTok struct {
		ClientKey    string `mapstructure:"client_key"`
		ClientSecret string `mapstructure:"client_secret"`
		RedirectURL  string `mapstructure:"redirect_url"`
		StudioBase   string `mapstructure:"studio_base"`
		Mock         bool   `mapstructure:"mock"`
	} `mapstructure:"tiktok"`

	Douyin struct {
		ClientKey    string `mapstructure:"client_key"`
		ClientSecret string `mapstructure:"client_secret"`
		RedirectURL  string `mapstructure:"redirect_url"`
		Mock         bool   `mapstructure:"mock"`
	} `mapstructure:"douyin"`

	AI struct {
		Endpoint string `mapstructure:"endpoint"` // OpenAI-compatible chat/completions base
		APIKey   string `mapstructure:"api_key"`
		Model    string `mapstructure:"model"`
	} `mapstructure:"ai"`

	Promo struct {
		FontName string `mapstructure:"font_name"` // libass/fontconfig face used for captions
		BGMPath  string `mapstructure:"bgm_path"`   // optional licensed music track
		PhotoSec int    `mapstructure:"photo_sec"`  // seconds per photo slide
	} `mapstructure:"promo"`

	FFmpeg struct {
		Path   string `mapstructure:"path"`
		TmpDir string `mapstructure:"tmp_dir"`
	} `mapstructure:"ffmpeg"`

	TkPostAI struct {
		AppID      string `mapstructure:"appid"`
		SigningKey string `mapstructure:"signing_key"`
	} `mapstructure:"tkpostai"`

	DramaCut struct {
		BaseURL   string `mapstructure:"base_url"`
		Bearer    string `mapstructure:"bearer"`
		SourceKey string `mapstructure:"source_key"`
		TenantID  string `mapstructure:"tenant_id"`
	} `mapstructure:"dramacut"`

	Integration struct {
		Token       string `mapstructure:"token"`
		DownloadBase string `mapstructure:"download_base"`
	} `mapstructure:"integration"`
}

func Load(path string) (*Config, error) {
	v := viper.New()
	v.SetConfigFile(path)
	if err := v.ReadInConfig(); err != nil {
		return nil, err
	}
	var c Config
	if err := v.Unmarshal(&c); err != nil {
		return nil, err
	}
	if c.Server.Port == 0 {
		c.Server.Port = 8080
	}
	if c.App.Timezone == "" {
		c.App.Timezone = "UTC"
	}
	if len(c.App.CheckinRewards) == 0 {
		c.App.CheckinRewards = []int{50, 50, 50, 50, 50, 50, 99}
	}
	if c.TikTok.StudioBase == "" {
		c.TikTok.StudioBase = "https://studio.likeviewly.com"
	}
	if c.Douyin.RedirectURL == "" {
		c.Douyin.RedirectURL = "https://api.likeviewly.com/api/douyin/callback"
	}
	if c.Promo.FontName == "" {
		c.Promo.FontName = "Noto Sans CJK SC"
	}
	if c.Promo.PhotoSec == 0 {
		c.Promo.PhotoSec = 3
	}
	if c.FFmpeg.Path == "" {
		c.FFmpeg.Path = "ffmpeg"
	}
	if c.FFmpeg.TmpDir == "" {
		c.FFmpeg.TmpDir = os.TempDir()
	}
	return &c, nil
}
