package discordsignup

import (
	"fmt"
	"os"
	"strings"

	"github.com/kayushkin/llm-bridge/servicesettings"
)

// LLMBridge is llm-bridge-server, where file-store and message-store live
// once the consolidation lands. Calls there carry the bridge's service token,
// which acts as the operator; message-store calls also name the person whose
// records they make, because the bridge's message-store makes every record
// owned by the principal that makes it.
type LLMBridge struct {
	BaseURL                string
	ServiceToken           string
	RecordOwnerPrincipalID string
}

// Where llm-bridge-server serves the stores this service calls.
const (
	llmBridgeFileStorageMount  = "/file-storage"
	llmBridgeMessageStoreMount = "/messages"
)

// llmBridgeServiceTokenVariable is the line of the token file that holds the
// token.
const llmBridgeServiceTokenVariable = "LLMBRIDGE_SERVICE_TOKEN"

// LLMBridgeFromSettings answers nil when llm_bridge_url is empty: the
// standalone stores are called as before. Set, it needs a usable token file
// and the record owner; a bridge setting set without the address is an error
// too, because someone believes it does something.
func LLMBridgeFromSettings(settings *servicesettings.Registry) (*LLMBridge, error) {
	baseURL := strings.TrimRight(settings.String(SettingLLMBridgeURL), "/")
	tokenFile := settings.String(SettingLLMBridgeServiceTokenFile)
	owner := settings.String(SettingMessageRecordOwnerPrincipalID)
	if baseURL == "" {
		if tokenFile != "" || owner != "" {
			return nil, fmt.Errorf("DISCORD_SIGNUP_LLM_BRIDGE_SERVICE_TOKEN_FILE or DISCORD_SIGNUP_MESSAGE_RECORD_OWNER_PRINCIPAL_ID is set but DISCORD_SIGNUP_LLM_BRIDGE_URL is not")
		}
		return nil, nil
	}
	if tokenFile == "" {
		return nil, fmt.Errorf("DISCORD_SIGNUP_LLM_BRIDGE_URL is set but DISCORD_SIGNUP_LLM_BRIDGE_SERVICE_TOKEN_FILE is not")
	}
	if !strings.HasPrefix(owner, "principal_") {
		return nil, fmt.Errorf("DISCORD_SIGNUP_LLM_BRIDGE_URL is set but DISCORD_SIGNUP_MESSAGE_RECORD_OWNER_PRINCIPAL_ID is %q, not a principal id", owner)
	}
	token, err := ReadLLMBridgeServiceTokenFile(tokenFile)
	if err != nil {
		return nil, err
	}
	return &LLMBridge{BaseURL: baseURL, ServiceToken: token, RecordOwnerPrincipalID: owner}, nil
}

// ReadLLMBridgeServiceTokenFile answers the LLMBRIDGE_SERVICE_TOKEN line of
// path and nothing else of it. The file must be readable by its owner alone
// and hold a token; the error never carries the token.
func ReadLLMBridgeServiceTokenFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("llm-bridge service token file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("llm-bridge service token file %s is mode %o; it must be readable by its owner alone", path, info.Mode().Perm())
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("llm-bridge service token file: %w", err)
	}
	for _, line := range strings.Split(string(content), "\n") {
		if value, found := strings.CutPrefix(strings.TrimSpace(line), llmBridgeServiceTokenVariable+"="); found {
			if value = strings.TrimSpace(value); value != "" {
				return value, nil
			}
		}
	}
	return "", fmt.Errorf("llm-bridge service token file %s holds no %s line with a value", path, llmBridgeServiceTokenVariable)
}
