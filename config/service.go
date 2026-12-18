package config

import "github.com/layou233/zbproxy/v3/common/network"

type Service struct {
	Name          string
	TargetAddress string `json:",omitempty"`
	TargetPort    uint16 `json:",omitempty"`
	Listen        uint16

	EnableProxyProtocol bool                          `json:",omitempty"`
	IPAccess            access                        `json:",omitempty"`
	Minecraft           *MinecraftService             `json:",omitempty"`
	TLSSniffing         *tlsSniffing                  `json:",omitempty"`
	SocketOptions       *network.InboundSocketOptions `json:",omitempty"`
	Outbound            proxyOptions                  `json:",omitempty"`
}

type access struct {
	Mode        string   // 'allow', 'block', 'search', or empty
	ListTags    []string `json:",omitempty"`
	LowerCase   bool     `json:",omitempty"`
	SearchParam string   `json:",omitempty"` // for search mode, e.g. "planId"
	PlanId      string   `json:",omitempty"` // deprecated: the API now resolves the active plan from the bound UUID, so this value is no longer sent
	APIToken    string   `json:",omitempty"` // bearer token for the external API in search mode; env UUID_SYSTEM_TOKEN takes precedence
}

type MinecraftService struct {
	EnableHostnameRewrite bool   `json:",omitempty"`
	RewrittenHostname     string `json:",omitempty"`

	OnlineCount onlineCount

	IgnoreFMLSuffix   bool `json:",omitempty"`
	IgnoreSRVRedirect bool `json:",omitempty"`

	HostnameAccess access          `json:",omitempty"`
	NameAccess     access          `json:",omitempty"`
	TrafficControl *trafficControl `json:",omitempty"`

	PingMode        string
	MotdFavicon     string
	MotdDescription string
}

// trafficControl overrides the defaults of per-plan traffic enforcement. The
// bandwidth cap and traffic quota themselves come from the subscription API
// (data.limits), where 0 means unlimited.
type trafficControl struct {
	OverQuotaBytesPerSec  int64  `json:",omitempty"` // bytes/s after the quota is exhausted; default 8192 (64 kbps)
	ReportIntervalSeconds int    `json:",omitempty"` // usage report interval; default 60
	QuotaExceededMessage  string `json:",omitempty"` // login kick reason when the quota is already exhausted
}

type onlineCount struct {
	Max            int32
	Online         int32
	EnableMaxLimit bool
	Sample         any `json:",omitempty"`
}

type tlsSniffing struct {
	RejectNonTLS     bool
	RejectIfNonMatch bool     `json:",omitempty"`
	SNIAllowListTags []string `json:",omitempty"`
}

type proxyOptions struct {
	Type    string `json:",omitempty"`
	Network string `json:",omitempty"`
	Address string `json:",omitempty"`
}
