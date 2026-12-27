package minecraft

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/layou233/zbproxy/v3/common/mcprotocol"
)

func TestApplyForbiddenSubscription(t *testing.T) {
	tests := []struct {
		name      string
		errorCode string
		message   string
		wantQQ    bool
		wantEmail bool
	}{
		{
			name:      "not bound QQ",
			errorCode: "NOT_BIND_QQ",
			message:   "未绑定QQ，请先前往个人中心绑定QQ",
			wantQQ:    true,
		},
		{
			name:      "not bound email or Afdian",
			errorCode: "NOT_BIND_EMAIL_AFDIAN",
			message:   "未绑定邮箱或爱发电，请先前往个人中心绑定",
			wantEmail: true,
		},
		{
			name:      "empty error falls back to QQ",
			errorCode: "",
			wantQQ:    true,
		},
		{
			name:      "unknown error falls back to QQ",
			errorCode: "UNKNOWN_ERROR",
			wantQQ:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := &subscriptionResult{}
			applyForbiddenSubscription(result, &uuidSystemAPIResponse{
				Code:    403,
				Error:   tc.errorCode,
				Message: tc.message,
			})
			if result.needBindQQ != tc.wantQQ || result.needBindEmailAfdian != tc.wantEmail {
				t.Fatalf("needBindQQ=%v needBindEmailAfdian=%v, want QQ=%v email=%v",
					result.needBindQQ, result.needBindEmailAfdian, tc.wantQQ, tc.wantEmail)
			}
			if result.bindingMessage != tc.message {
				t.Fatalf("bindingMessage=%q, want %q", result.bindingMessage, tc.message)
			}
			if result.allowed || result.bindingConflict || result.apiErr != "" {
				t.Fatalf("unexpected result fields: %+v", *result)
			}
		})
	}
}

func TestUUIDSystem403ResponseParsing(t *testing.T) {
	responses := []struct {
		name      string
		raw       string
		wantError string
		wantMsg   string
	}{
		{
			name:      "string code",
			raw:       `{"code":"403","error":"NOT_BIND_QQ","message":"未绑定QQ，请先前往个人中心绑定QQ"}`,
			wantError: "NOT_BIND_QQ",
			wantMsg:   "未绑定QQ，请先前往个人中心绑定QQ",
		},
		{
			name:      "number code",
			raw:       `{"code":403,"error":"NOT_BIND_EMAIL_AFDIAN","message":"未绑定邮箱或爱发电，请先前往个人中心绑定"}`,
			wantError: "NOT_BIND_EMAIL_AFDIAN",
			wantMsg:   "未绑定邮箱或爱发电，请先前往个人中心绑定",
		},
	}
	for _, tc := range responses {
		t.Run(tc.name, func(t *testing.T) {
			var apiResp uuidSystemAPIResponse
			if err := json.Unmarshal([]byte(tc.raw), &apiResp); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			if int(apiResp.Code) != 403 {
				t.Fatalf("code=%d, want 403", int(apiResp.Code))
			}
			if apiResp.Error != tc.wantError {
				t.Fatalf("error=%q, want %q", apiResp.Error, tc.wantError)
			}
			if apiResp.Message != tc.wantMsg {
				t.Fatalf("message=%q, want %q", apiResp.Message, tc.wantMsg)
			}
			result := &subscriptionResult{}
			applyForbiddenSubscription(result, &apiResp)
			if tc.wantError == "NOT_BIND_QQ" && !result.needBindQQ {
				t.Fatal("expected needBindQQ for NOT_BIND_QQ")
			}
			if tc.wantError == "NOT_BIND_EMAIL_AFDIAN" && !result.needBindEmailAfdian {
				t.Fatal("expected needBindEmailAfdian for NOT_BIND_EMAIL_AFDIAN")
			}
		})
	}
}

func TestBindingKickMessages(t *testing.T) {
	assertContains := func(t *testing.T, msg mcprotocol.Message, want string) {
		t.Helper()
		raw, err := msg.MarshalJSON()
		if err != nil {
			t.Fatalf("marshal kick message: %v", err)
		}
		if text := string(raw); !strings.Contains(text, want) {
			t.Fatalf("kick message %q does not contain %q", text, want)
		}
	}

	assertContains(t, generatePlayerNotBoundQQ(nil, "Tester", ""), defaultNotBoundQQMessage)
	assertContains(t, generatePlayerNotBoundEmailAfdian(nil, "Tester", ""), defaultNotBoundEmailAfdianMessage)
	assertContains(t, generatePlayerNotBoundQQ(nil, "Tester", "API reason"), "API reason")
	assertContains(t, generatePlayerNotBoundEmailAfdian(nil, "Tester", "API reason"), "API reason")
}
