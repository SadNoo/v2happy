package jsonlite

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"v2ray.com/core"
	"v2ray.com/core/app/dispatcher"
	appdns "v2ray.com/core/app/dns"
	applog "v2ray.com/core/app/log"
	apppolicy "v2ray.com/core/app/policy"
	"v2ray.com/core/app/proxyman"
	appsspanel "v2ray.com/core/app/sspanel"
	appstats "v2ray.com/core/app/stats"
	"v2ray.com/core/common"
	"v2ray.com/core/common/cmdarg"
	commonlog "v2ray.com/core/common/log"
	"v2ray.com/core/common/serial"
	"v2ray.com/core/main/confloader"
	"v2ray.com/core/proxy/freedom"
)

type liteConfig struct {
	Log       *liteLogConfig     `json:"log"`
	SSPanel   *liteSSPanelConfig `json:"sspanel"`
	Policy    *litePolicyConfig  `json:"policy"`
	Outbounds []liteOutbound     `json:"outbounds"`
}

type liteLogConfig struct {
	Access   string `json:"access"`
	Error    string `json:"error"`
	LogLevel string `json:"loglevel"`
}

type litePolicyConfig struct {
	Levels map[uint32]*litePolicy `json:"levels"`
	System *liteSystemPolicy      `json:"system"`
}

type litePolicy struct {
	Handshake         *uint32 `json:"handshake"`
	ConnectionIdle    *uint32 `json:"connIdle"`
	UplinkOnly        *uint32 `json:"uplinkOnly"`
	DownlinkOnly      *uint32 `json:"downlinkOnly"`
	StatsUserUplink   bool    `json:"statsUserUplink"`
	StatsUserDownlink bool    `json:"statsUserDownlink"`
	BufferSize        *int32  `json:"bufferSize"`
}

type liteSystemPolicy struct {
	StatsInboundUplink    bool `json:"statsInboundUplink"`
	StatsInboundDownlink  bool `json:"statsInboundDownlink"`
	StatsOutboundUplink   bool `json:"statsOutboundUplink"`
	StatsOutboundDownlink bool `json:"statsOutboundDownlink"`
}

type liteSSPanelMySQLConfig struct {
	Host     string  `json:"host"`
	Port     *uint32 `json:"port"`
	User     string  `json:"user"`
	Password string  `json:"password"`
	DBName   string  `json:"dbname"`
}

type liteSSPanelConfig struct {
	NodeId              uint32                  `json:"nodeid"`
	NodeIds             []uint32                `json:"nodeids"`
	CheckRate           uint32                  `json:"checkRate"`
	SpeedTestCheckRate  uint32                  `json:"SpeedTestCheckRate"`
	PanelUrl            string                  `json:"panelUrl"`
	PanelKey            string                  `json:"panelKey"`
	DownWithPanel       uint32                  `json:"downWithPanel"`
	MuRegex             string                  `json:"mu_regex"`
	MuSuffix            string                  `json:"mu_suffix"`
	MySQL               *liteSSPanelMySQLConfig `json:"mysql"`
	PanelType           string                  `json:"paneltype"`
	UseMySQL            uint32                  `json:"usemysql"`
	CFKey               string                  `json:"cf_key"`
	CFEmail             string                  `json:"cf_email"`
	ProxyTCP            bool                    `json:"proxy_tcp"`
	AliKey              string                  `json:"ali_key"`
	AliSecret           string                  `json:"ali_secret"`
	CacheDurationSec    uint32                  `json:"cache_duration_sec"`
	HTMLPath            string                  `json:"html_path"`
	TrafficReportSec    uint32                  `json:"trafficReportSec"`
	AliveIPReportSec    uint32                  `json:"aliveIpReportSec"`
	NodeReportSec       uint32                  `json:"nodeReportSec"`
	OnlineReportSec     uint32                  `json:"onlineReportSec"`
	MemoryReportSec     uint32                  `json:"memoryReportSec"`
	DetectRuleMaxCount  uint32                  `json:"detectRuleMaxCount"`
	DetectRuleMaxLength uint32                  `json:"detectRuleMaxLength"`
	ForceMemoryRelease  bool                    `json:"forceMemoryRelease"`
}

type liteOutbound struct {
	Protocol string `json:"protocol"`
	Tag      string `json:"tag"`
}

func loadConfig(input interface{}) (*core.Config, error) {
	var reader io.Reader
	switch value := input.(type) {
	case cmdarg.Arg:
		if len(value) != 1 {
			return nil, fmt.Errorf("jsonlite requires exactly one config file, got %d", len(value))
		}
		loaded, err := confloader.LoadConfig(value[0])
		if err != nil {
			return nil, err
		}
		reader = loaded
	case io.Reader:
		reader = value
	default:
		return nil, fmt.Errorf("unsupported config input")
	}

	var cfg liteConfig
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("invalid jsonlite config: %w", err)
	}
	var trailing interface{}
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("invalid jsonlite config: multiple JSON values")
		}
		return nil, fmt.Errorf("invalid jsonlite config trailing content: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return cfg.build()
}

func (c *liteConfig) validate() error {
	if c.SSPanel == nil {
		return fmt.Errorf("jsonlite config requires sspanel")
	}
	return c.SSPanel.validate()
}

func (c *liteSSPanelConfig) validate() error {
	if c.NodeId == 0 && len(c.NodeIds) == 0 {
		return fmt.Errorf("jsonlite config requires sspanel.nodeid or sspanel.nodeids")
	}
	seen := make(map[uint32]struct{}, len(c.NodeIds))
	for _, nodeID := range c.NodeIds {
		if nodeID == 0 {
			return fmt.Errorf("jsonlite config sspanel.nodeids must contain only positive values")
		}
		if _, found := seen[nodeID]; found {
			return fmt.Errorf("jsonlite config contains duplicate sspanel.nodeids value %d", nodeID)
		}
		seen[nodeID] = struct{}{}
	}
	if c.NodeId != 0 && len(c.NodeIds) > 0 && c.NodeId != c.NodeIds[0] {
		return fmt.Errorf("jsonlite config sspanel.nodeid must match the first sspanel.nodeids value")
	}
	if c.UseMySQL != 1 {
		return fmt.Errorf("jsonlite config requires sspanel.usemysql to be 1")
	}
	if c.MySQL == nil {
		return fmt.Errorf("jsonlite config requires sspanel.mysql")
	}
	if strings.TrimSpace(c.MySQL.Host) == "" {
		return fmt.Errorf("jsonlite config requires sspanel.mysql.host")
	}
	if c.MySQL.Port != nil && (*c.MySQL.Port == 0 || *c.MySQL.Port > 65535) {
		return fmt.Errorf("jsonlite config sspanel.mysql.port must be between 1 and 65535")
	}
	if strings.TrimSpace(c.MySQL.User) == "" {
		return fmt.Errorf("jsonlite config requires sspanel.mysql.user")
	}
	if strings.TrimSpace(c.MySQL.DBName) == "" {
		return fmt.Errorf("jsonlite config requires sspanel.mysql.dbname")
	}
	return nil
}

func (c *liteConfig) build() (*core.Config, error) {
	config := &core.Config{
		App: []*serial.TypedMessage{
			serial.ToTypedMessage(buildLogConfig(c.Log)),
			serial.ToTypedMessage(&dispatcher.Config{}),
			serial.ToTypedMessage(&proxyman.InboundConfig{}),
			serial.ToTypedMessage(&proxyman.OutboundConfig{}),
			serial.ToTypedMessage(&appstats.Config{}),
			serial.ToTypedMessage(&appdns.Config{}),
		},
	}

	if c.Policy != nil {
		config.App = append(config.App, serial.ToTypedMessage(c.Policy.build()))
	} else if c.SSPanel != nil {
		config.App = append(config.App, serial.ToTypedMessage(defaultSSPanelPolicy()))
	}

	if c.SSPanel != nil {
		config.App = append(config.App, serial.ToTypedMessage(c.SSPanel.build()))
	}

	outbounds := c.Outbounds
	if len(outbounds) == 0 {
		outbounds = []liteOutbound{{Protocol: "freedom"}}
	}
	for _, outbound := range outbounds {
		if outbound.Protocol == "" {
			outbound.Protocol = "freedom"
		}
		if strings.ToLower(outbound.Protocol) != "freedom" {
			return nil, fmt.Errorf("jsonlite only supports freedom outbound, got %s", outbound.Protocol)
		}
		config.Outbound = append(config.Outbound, &core.OutboundHandlerConfig{
			Tag:            outbound.Tag,
			SenderSettings: serial.ToTypedMessage(&proxyman.SenderConfig{}),
			ProxySettings:  serial.ToTypedMessage(&freedom.Config{}),
		})
	}

	return config, nil
}

func (c *liteSSPanelConfig) build() *appsspanel.Config {
	config := &appsspanel.Config{
		NodeId:              c.NodeId,
		NodeIds:             c.NodeIds,
		CheckRate:           c.CheckRate,
		SpeedTestCheckRate:  c.SpeedTestCheckRate,
		PanelUrl:            c.PanelUrl,
		PanelKey:            c.PanelKey,
		DownWithPanel:       c.DownWithPanel,
		MuRegex:             c.MuRegex,
		MuSuffix:            c.MuSuffix,
		PanelType:           c.PanelType,
		UseMySQL:            c.UseMySQL,
		CFKey:               c.CFKey,
		CFEmail:             c.CFEmail,
		ProxyTCP:            c.ProxyTCP,
		AliKey:              c.AliKey,
		AliSecret:           c.AliSecret,
		CacheDurationSec:    c.CacheDurationSec,
		HTMLPath:            c.HTMLPath,
		TrafficReportSec:    c.TrafficReportSec,
		AliveIPReportSec:    c.AliveIPReportSec,
		NodeReportSec:       c.NodeReportSec,
		OnlineReportSec:     c.OnlineReportSec,
		MemoryReportSec:     c.MemoryReportSec,
		DetectRuleMaxCount:  c.DetectRuleMaxCount,
		DetectRuleMaxLength: c.DetectRuleMaxLength,
		ForceMemoryRelease:  c.ForceMemoryRelease,
	}
	if c.MySQL != nil {
		port := uint32(3306)
		if c.MySQL.Port != nil {
			port = *c.MySQL.Port
		}
		config.MySQL = &appsspanel.MySQLConfig{
			Host:     c.MySQL.Host,
			Port:     port,
			User:     c.MySQL.User,
			Password: c.MySQL.Password,
			DBName:   c.MySQL.DBName,
		}
	}
	return config
}

func buildLogConfig(c *liteLogConfig) *applog.Config {
	config := &applog.Config{
		AccessLogType: applog.LogType_None,
		ErrorLogType:  applog.LogType_Console,
		ErrorLogLevel: commonlog.Severity_Warning,
	}
	if c == nil {
		return config
	}
	if c.Access == "none" {
		config.AccessLogType = applog.LogType_None
	} else if c.Access != "" {
		config.AccessLogType = applog.LogType_File
		config.AccessLogPath = c.Access
	}
	if c.Error == "none" {
		config.ErrorLogType = applog.LogType_None
	} else if c.Error != "" {
		config.ErrorLogType = applog.LogType_File
		config.ErrorLogPath = c.Error
	}
	switch strings.ToLower(c.LogLevel) {
	case "debug":
		config.ErrorLogLevel = commonlog.Severity_Debug
	case "info":
		config.ErrorLogLevel = commonlog.Severity_Info
	case "error":
		config.ErrorLogLevel = commonlog.Severity_Error
	case "none":
		config.ErrorLogType = applog.LogType_None
		config.AccessLogType = applog.LogType_None
	}
	return config
}

func (c *litePolicyConfig) build() *apppolicy.Config {
	levels := make(map[uint32]*apppolicy.Policy, len(c.Levels))
	for level, policy := range c.Levels {
		if policy == nil {
			continue
		}
		levels[level] = policy.build()
	}
	config := &apppolicy.Config{Level: levels}
	if c.System != nil {
		config.System = &apppolicy.SystemPolicy{
			Stats: &apppolicy.SystemPolicy_Stats{
				InboundUplink:    c.System.StatsInboundUplink,
				InboundDownlink:  c.System.StatsInboundDownlink,
				OutboundUplink:   c.System.StatsOutboundUplink,
				OutboundDownlink: c.System.StatsOutboundDownlink,
			},
		}
	}
	return config
}

func (p *litePolicy) build() *apppolicy.Policy {
	timeout := &apppolicy.Policy_Timeout{}
	if p.Handshake != nil {
		timeout.Handshake = &apppolicy.Second{Value: *p.Handshake}
	}
	if p.ConnectionIdle != nil {
		timeout.ConnectionIdle = &apppolicy.Second{Value: *p.ConnectionIdle}
	}
	if p.UplinkOnly != nil {
		timeout.UplinkOnly = &apppolicy.Second{Value: *p.UplinkOnly}
	}
	if p.DownlinkOnly != nil {
		timeout.DownlinkOnly = &apppolicy.Second{Value: *p.DownlinkOnly}
	}
	policy := &apppolicy.Policy{
		Timeout: timeout,
		Stats: &apppolicy.Policy_Stats{
			UserUplink:   p.StatsUserUplink,
			UserDownlink: p.StatsUserDownlink,
		},
	}
	if p.BufferSize != nil {
		bufferSize := int32(-1)
		if *p.BufferSize >= 0 {
			bufferSize = *p.BufferSize * 1024
		}
		policy.Buffer = &apppolicy.Policy_Buffer{Connection: bufferSize}
	}
	return policy
}

func defaultSSPanelPolicy() *apppolicy.Config {
	handshake := uint32(4)
	connIdle := uint32(120)
	uplinkOnly := uint32(2)
	downlinkOnly := uint32(5)
	bufferSize := int32(16)
	return (&litePolicyConfig{
		Levels: map[uint32]*litePolicy{
			0: {
				Handshake:         &handshake,
				ConnectionIdle:    &connIdle,
				UplinkOnly:        &uplinkOnly,
				DownlinkOnly:      &downlinkOnly,
				StatsUserUplink:   true,
				StatsUserDownlink: true,
				BufferSize:        &bufferSize,
			},
		},
	}).build()
}

func init() {
	common.Must(core.RegisterConfigLoader(&core.ConfigFormat{
		Name:      "JSON",
		Extension: []string{"json"},
		Loader:    loadConfig,
	}))
}
