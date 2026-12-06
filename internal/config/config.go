package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// AppConfig 存储全部本地持久化配置，可在 WebUI 中直接修改保存
type AppConfig struct {
	// 数据源与扫描参数
	SourceMode  string `json:"sourceMode"`  // official_v4, official_v6, custom_file, sub_url, paste
	SubURL      string `json:"subUrl"`      // 订阅链接 (如 revscan Gist Raw URL)
	Port        int    `json:"port"`        // 测试端口 (默认 443)
	Threads     int    `json:"threads"`     // Stage1 并发数 (默认 120)
	SampleLimit int    `json:"sampleLimit"` // 官方网段抽样上限 (0=全量/24，默认 1500)
	TimeoutMS   int    `json:"timeoutMs"`   // 最大有效延迟 (ms，默认 800)
	TestRounds  int    `json:"testRounds"`  // Stage2 握手测试轮次 (默认 6)
	UseTLS      bool   `json:"useTls"`      // Stage2 是否执行真实 TLS 握手 (默认 true)
	MaxLossPct  float64 `json:"maxLossPct"` // 允许最大丢包率 % (默认 20)
	ColoFilter  string `json:"coloFilter"`  // 指定机房过滤 (如 HKG,NRT,SJC)
	TraceHost   string `json:"traceHost"`   // 握手与 trace 检测域名 (默认 cloudflare.com)

	// 下载测速参数
	SpeedURL      string  `json:"speedUrl"`      // 测速下载地址
	SpeedTopN     int     `json:"speedTopN"`     // 一键自动测速前 N 个 (默认 15)
	SpeedDuration int     `json:"speedDuration"` // 单 IP 测速时长秒 (默认 5)
	MinSpeedMBps  float64 `json:"minSpeedMbps"`  // 最低平均下载速度过滤 MB/s (默认 0)

	// 自动导出
	AutoExport bool `json:"autoExport"` // 自动写出 best_ip.txt 和 result.csv
	ExportTopN int  `json:"exportTopN"` // best_ip.txt 保留前 N 个 (0=全部)

	// Gist 上传配置
	GistEnabled bool   `json:"gistEnabled"`
	GistToken   string `json:"gistToken"`
	GistID      string `json:"gistId"`

	// Telegram 推送配置
	TGEnabled   bool   `json:"tgEnabled"`
	TGBotToken  string `json:"tgBotToken"`
	TGChatID    string `json:"tgChatId"`    // 私聊：发完整汇总 (含 Gist) + 明细文件
	TGChannelID string `json:"tgChannelId"` // 频道：仅发明细文件，不发 Gist
	TGGroupID   string `json:"tgGroupId"`   // 群组：仅发明细文件，不发 Gist

	// Cloudflare DNS 自动换绑配置
	CFDNSEnabled bool   `json:"cfDnsEnabled"`
	CFAPIToken   string `json:"cfApiToken"`
	CFZoneID     string `json:"cfZoneId"`
	CFDomain     string `json:"cfDomain"`
	CFDnsCount   int    `json:"cfDnsCount"`
	CFProxied    bool   `json:"cfProxied"`
}

// DefaultConfig 返回面向 Windows 本地宽带优选的合理默认配置
func DefaultConfig() AppConfig {
	return AppConfig{
		SourceMode:    "official_v4",
		Port:          443,
		Threads:       120,
		SampleLimit:   1500,
		TimeoutMS:     800,
		TestRounds:    6,
		UseTLS:        true,
		MaxLossPct:    20,
		TraceHost:     "cloudflare.com",
		SpeedURL:      "https://speed.cloudflare.com/__down?bytes=50000000",
		SpeedTopN:     15,
		SpeedDuration: 5,
		MinSpeedMBps:  0,
		AutoExport:    true,
		ExportTopN:    20,
		CFDnsCount:    5,
		CFProxied:     false,
	}
}

// Manager 线程安全地管理配置文件读写
type Manager struct {
	mu       sync.RWMutex
	filePath string
	cfg      AppConfig
}

func NewManager(dataDir string) (*Manager, error) {
	p := "config.json"
	if dataDir != "" {
		p = filepath.Join(dataDir, "config.json")
	}
	m := &Manager{
		filePath: p,
		cfg:      DefaultConfig(),
	}
	if err := m.Load(); err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return m, nil
}

func (m *Manager) Load() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	raw, err := os.ReadFile(m.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return m.saveLocked()
		}
		return err
	}
	cfg := DefaultConfig()
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return err
	}
	normalizeConfig(&cfg)
	m.cfg = cfg
	return nil
}

func (m *Manager) Get() AppConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

func (m *Manager) Update(next AppConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	normalizeConfig(&next)
	m.cfg = next
	return m.saveLocked()
}

func (m *Manager) SetGistID(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg.GistID = id
	return m.saveLocked()
}

func (m *Manager) saveLocked() error {
	dir := filepath.Dir(m.filePath)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return err
		}
	}
	data, err := json.MarshalIndent(m.cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.filePath, data, 0600)
}

func normalizeConfig(c *AppConfig) {
	if c.SourceMode == "" {
		c.SourceMode = "official_v4"
	}
	if c.Port <= 0 || c.Port > 65535 {
		c.Port = 443
	}
	if c.Threads <= 0 {
		c.Threads = 120
	} else if c.Threads > 1000 {
		c.Threads = 1000
	}
	if c.SampleLimit < 0 {
		c.SampleLimit = 0
	}
	if c.TimeoutMS <= 0 {
		c.TimeoutMS = 800
	}
	if c.TestRounds <= 0 {
		c.TestRounds = 6
	} else if c.TestRounds > 30 {
		c.TestRounds = 30
	}
	if c.MaxLossPct < 0 || c.MaxLossPct > 100 {
		c.MaxLossPct = 20
	}
	if c.TraceHost == "" {
		c.TraceHost = "cloudflare.com"
	}
	if c.SpeedURL == "" || c.SpeedURL == "https://speed.cloudflare.com/__down?bytes=100000000" {
		c.SpeedURL = "https://speed.cloudflare.com/__down?bytes=50000000"
	}
	if c.SpeedTopN <= 0 {
		c.SpeedTopN = 15
	}
	if c.SpeedDuration <= 0 {
		c.SpeedDuration = 5
	} else if c.SpeedDuration > 30 {
		c.SpeedDuration = 30
	}
	if c.CFDnsCount <= 0 {
		c.CFDnsCount = 5
	}
}
