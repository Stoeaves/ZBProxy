package minecraft

import (
	"fmt"
	"time"

	"github.com/layou233/zbproxy/v3/common/mcprotocol"
	"github.com/layou233/zbproxy/v3/config"
)

func generateKickMessage(s *config.Outbound, name string) mcprotocol.Message {
	return mcprotocol.Message{
		Color: mcprotocol.White,
		Extra: []mcprotocol.Message{
			{Bold: true, Color: mcprotocol.Red, Text: "温馨"},
			{Bold: true, Text: "提示"},
			{Text: " - "},
			{Bold: true, Color: mcprotocol.Gold, Text: "连接失败\n"},

			{Text: "您的连接已被拒绝\n"},
			{Text: "原因: "},
			{Color: mcprotocol.LightPurple, Text: "您没有权限访问此服务器\n"},
			{Text: "请检查服务是否过期或者是否购买\n"},
			{Color: mcprotocol.Gold, Text: "若已购买请稍等片刻再连，数据同步需要时间\n\n"},

			{
				Color: mcprotocol.Gray,
				Text: fmt.Sprintf("时间戳: %d | 玩家名: %s\n",
					time.Now().UnixMilli(), name),
			},
			{Text: "爱发电: "},
			{
				Color: mcprotocol.Aqua, UnderLined: true,
				Text: "https://ifdian.net/a/stoeaves\n",
			},
			{Text: "官网: "},
			{
				Color: mcprotocol.Gray, UnderLined: true,
				Text: "https://stiper.im",
			},
		},
	}
}

func generatePlayerNumberLimitExceededMessage(s *config.Outbound, name string) mcprotocol.Message {
	return mcprotocol.Message{
		Color: mcprotocol.White,
		Extra: []mcprotocol.Message{
			{Bold: true, Color: mcprotocol.Red, Text: "温馨"},
			{Bold: true, Text: "提示"},
			{Text: " - "},
			{Bold: true, Color: mcprotocol.Gold, Text: "连接失败\n"},

			{Text: "您的连接已被拒绝\n"},
			{Text: "原因: "},
			{Color: mcprotocol.LightPurple, Text: "服务器最大人数已达到上限\n"},
			{Text: "联系管理员寻求帮助\n\n"},

			{
				Color: mcprotocol.Gray,
				Text: fmt.Sprintf("时间戳: %d | 玩家名: %s\n",
					time.Now().UnixMilli(), name),
			},
			{Text: "爱发电: "},
			{
				Color: mcprotocol.Aqua, UnderLined: true,
				Text: "https://ifdian.net/a/stoeaves\n",
			},
			{Text: "官网: "},
			{
				Color: mcprotocol.Gray, UnderLined: true,
				Text: "https://stiper.im",
			},
		},
	}
}

func generateBindingConflictMessage(s *config.Outbound, name string) mcprotocol.Message {
	return mcprotocol.Message{
		Color: mcprotocol.White,
		Extra: []mcprotocol.Message{
			{Bold: true, Color: mcprotocol.Red, Text: "温馨"},
			{Bold: true, Text: "提示"},
			{Text: " - "},
			{Bold: true, Color: mcprotocol.Gold, Text: "连接失败\n"},

			{Text: "您的连接已被拒绝\n"},
			{Text: "原因: "},
			{Color: mcprotocol.LightPurple, Text: "当前游戏账号存在绑定冲突\n"},
			{Text: "同一个游戏账号关联了多个网站账号\n"},
			{Color: mcprotocol.Gold, Text: "请前往官网同步账号，或联系管理员处理\n\n"},

			{
				Color: mcprotocol.Gray,
				Text: fmt.Sprintf("时间戳: %d | 玩家名: %s\n",
					time.Now().UnixMilli(), name),
			},
			{Text: "爱发电: "},
			{
				Color: mcprotocol.Aqua, UnderLined: true,
				Text: "https://ifdian.net/a/stoeaves\n",
			},
			{Text: "官网: "},
			{
				Color: mcprotocol.Gray, UnderLined: true,
				Text: "https://stiper.im",
			},
		},
	}
}

// Default binding prompts used when the UUID system API does not send a
// message (for example an older API version that only returns the error code).
const (
	defaultNotBoundQQMessage          = "未绑定QQ，请先前往个人中心绑定QQ"
	defaultNotBoundEmailAfdianMessage = "未绑定邮箱或爱发电，请先前往个人中心绑定"
)

// generatePlayerNotBoundQQ builds the kick message shown when the account that
// owns the plan has not bound QQ. reason is the message returned by the UUID
// system API; the built-in default is used when it is empty.
func generatePlayerNotBoundQQ(s *config.Outbound, name, reason string) mcprotocol.Message {
	return generateBindingRequiredMessage(s, name, reason, defaultNotBoundQQMessage)
}

// generatePlayerNotBoundEmailAfdian builds the kick message shown when the
// account has not bound an email address or Afdian account. reason is the
// message returned by the UUID system API; the built-in default is used when
// it is empty.
func generatePlayerNotBoundEmailAfdian(s *config.Outbound, name, reason string) mcprotocol.Message {
	return generateBindingRequiredMessage(s, name, reason, defaultNotBoundEmailAfdianMessage)
}

// generateBindingRequiredMessage renders the shared "binding required" login
// kick layout; the reason line comes from the API when present.
func generateBindingRequiredMessage(s *config.Outbound, name, reason, defaultReason string) mcprotocol.Message {
	if reason == "" {
		reason = defaultReason
	}
	return mcprotocol.Message{
		Color: mcprotocol.White,
		Extra: []mcprotocol.Message{
			{Bold: true, Color: mcprotocol.Red, Text: "温馨"},
			{Bold: true, Text: "提示"},
			{Text: " - "},
			{Bold: true, Color: mcprotocol.Gold, Text: "Stiper"},
			{Text: "\n"},

			{Text: reason + "\n\n"},

			{
				Color: mcprotocol.Gray,
				Text: fmt.Sprintf("时间戳: %d | 玩家名: %s\n",
					time.Now().UnixMilli(), name),
			},
			{Text: "爱发电: "},
			{
				Color: mcprotocol.Aqua, UnderLined: true,
				Text: "https://ifdian.net/a/stoeaves\n",
			},
			{Text: "官网: "},
			{
				Color: mcprotocol.Gray, UnderLined: true,
				Text: "https://stiper.im",
			},
		},
	}
}

func generateBanKickMessage(s *config.Outbound, name string) mcprotocol.Message {
	return mcprotocol.Message{
		Color: mcprotocol.White,
		Extra: []mcprotocol.Message{
			{Bold: true, Color: mcprotocol.Red, Text: "温馨"},
			{Bold: true, Text: "提示"},
			{Text: " - "},
			{Bold: true, Color: mcprotocol.Gold, Text: "连接失败\n"},

			{Text: "您的连接已被拒绝\n"},
			{Text: "原因: "},
			{Color: mcprotocol.LightPurple, Text: "您已被服务器封禁\n"},
			{Text: "请前往官网查看详情\n\n"},

			{
				Color: mcprotocol.Gray,
				Text: fmt.Sprintf("时间戳: %d | 玩家名: %s\n",
					time.Now().UnixMilli(), name),
			},
			{Text: "爱发电: "},
			{
				Color: mcprotocol.Aqua, UnderLined: true,
				Text: "https://ifdian.net/a/stoeaves\n",
			},
			{Text: "官网: "},
			{
				Color: mcprotocol.Gray, UnderLined: true,
				Text: "https://stiper.im",
			},
		},
	}
}

// generateTrafficExhaustedMessage builds the kick message shown when the
// account has no remaining traffic in the current cycle (either at login or
// when the connection is throttled and the player reconnects).
func generateTrafficExhaustedMessage(s *config.Outbound, name, reason string) mcprotocol.Message {
	return mcprotocol.Message{
		Color: mcprotocol.White,
		Extra: []mcprotocol.Message{
			{Bold: true, Color: mcprotocol.Red, Text: "温馨"},
			{Bold: true, Text: "提示"},
			{Text: " - "},
			{Bold: true, Color: mcprotocol.Gold, Text: "连接失败\n"},

			{Text: "您的连接已被拒绝\n"},
			{Text: "原因: "},
			{Color: mcprotocol.LightPurple, Text: reason + "\n"},
			{Color: mcprotocol.Gold, Text: "请前往官网升级套餐后重试\n\n"},

			{
				Color: mcprotocol.Gray,
				Text: fmt.Sprintf("时间戳: %d | 玩家名: %s\n",
					time.Now().UnixMilli(), name),
			},
			{Text: "爱发电: "},
			{
				Color: mcprotocol.Aqua, UnderLined: true,
				Text: "https://ifdian.net/a/stoeaves\n",
			},
			{Text: "官网: "},
			{
				Color: mcprotocol.Gray, UnderLined: true,
				Text: "https://stiper.im",
			},
		},
	}
}

func generateUnknownErrorMessage(s *config.Outbound, name string, errorType string) mcprotocol.Message {
	return mcprotocol.Message{
		Color: mcprotocol.White,
		Extra: []mcprotocol.Message{
			{Bold: true, Color: mcprotocol.Red, Text: "温馨"},
			{Bold: true, Text: "提示"},
			{Text: " - "},
			{Bold: true, Color: mcprotocol.Gold, Text: "连接失败\n"},

			{Text: "您的连接已被拒绝\n"},
			{Text: "原因: "},
			{Color: mcprotocol.LightPurple, Text: "未知错误\n"},
			{Text: "请将截图发送给管理员\n\n"},

			{
				Color: mcprotocol.Gray,
				Text: fmt.Sprintf("时间戳: %d | 玩家名: %s | 错误类型: %s\n",
					time.Now().UnixMilli(), name, errorType),
			},
			{Text: "爱发电: "},
			{
				Color: mcprotocol.Aqua, UnderLined: true,
				Text: "https://ifdian.net/a/stoeaves\n",
			},
			{Text: "官网: "},
			{
				Color: mcprotocol.Gray, UnderLined: true,
				Text: "https://stiper.im",
			},
		},
	}
}