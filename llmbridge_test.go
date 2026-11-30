package discordsignup

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kayushkin/llm-bridge/servicesettings"
)

// recordedBridgeCall is one request a fake llm-bridge-server saw.
type recordedBridgeCall struct {
	method, path, serviceToken, principalID, fileStoreToken string
}

// fakeLLMBridge answers the file-store and message-store routes this service
// calls, under the bridge's mounts, and records every call.
func fakeLLMBridge(t *testing.T) (*httptest.Server, func() []recordedBridgeCall) {
	t.Helper()
	var mutex sync.Mutex
	var calls []recordedBridgeCall
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mutex.Lock()
		calls = append(calls, recordedBridgeCall{r.Method, r.URL.Path, r.Header.Get("X-LLM-Bridge-Service-Token"), r.Header.Get("X-Principal-Id"), r.Header.Get("X-File-Store-Service-Token")})
		mutex.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/file-storage/files":
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":"file_000003"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/file-storage/files/file_000003/content":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("photo"))
		case r.Method == http.MethodDelete && r.URL.Path == "/file-storage/files/file_000003":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/messages/imports":
			w.Write([]byte(`{"id":"message_import_000001"}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/messages/imports/message_import_000001/"):
			w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server, func() []recordedBridgeCall {
		mutex.Lock()
		defer mutex.Unlock()
		return append([]recordedBridgeCall(nil), calls...)
	}
}

func writeServiceTokenFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "principal-gating-tokens.env")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func bridgeSettings(t *testing.T, variables map[string]string) *servicesettings.Registry {
	t.Helper()
	registry, err := NewSettingsRegistry(servicesettings.MapEnvironment(variables))
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

// With the bridge settings, avatar photos go to the bridge's /file-storage
// with the service token alone, and DM channels to its /messages with the
// service token and the record owner, never file-store's own token.
func TestWithTheBridgeSetBothStoresAreCalledThroughIt(t *testing.T) {
	server, calls := fakeLLMBridge(t)
	tokenFile := writeServiceTokenFile(t, "OTHER_SECRET=elsewhere\nLLMBRIDGE_SERVICE_TOKEN=bridge-token\n", 0o600)
	bridge, err := LLMBridgeFromSettings(bridgeSettings(t, map[string]string{
		"DISCORD_SIGNUP_LLM_BRIDGE_URL":                    server.URL + "/",
		"DISCORD_SIGNUP_LLM_BRIDGE_SERVICE_TOKEN_FILE":     tokenFile,
		"DISCORD_SIGNUP_MESSAGE_RECORD_OWNER_PRINCIPAL_ID": "principal_000001",
		"FILE_STORE_URL":           "http://127.0.0.1:1",
		"FILE_STORE_SERVICE_TOKEN": "file-token",
		"MESSAGE_STORE_URL":        "http://127.0.0.1:1",
	}))
	if err != nil || bridge == nil {
		t.Fatalf("LLMBridgeFromSettings = %+v, %v", bridge, err)
	}

	files := NewLLMBridgeFileStoreClient(bridge)
	id, err := files.UploadAvatarPhoto("42", "me.png", "image/png", []byte("photo"))
	if err != nil || id != "file_000003" {
		t.Fatalf("upload = %q, %v", id, err)
	}
	if content, _, err := files.PhotoContent(id); err != nil || string(content) != "photo" {
		t.Fatalf("content = %q, %v", content, err)
	}
	if err := files.PurgePhoto(id); err != nil {
		t.Fatalf("purge: %v", err)
	}
	messages := NewLLMBridgeMessageStoreClient(bridge)
	if err := messages.FileDirectMessageChannels("900", []DirectMessageChannel{{ChannelID: "300", DiscordUserID: "42"}}); err != nil {
		t.Fatalf("file dm channel: %v", err)
	}

	seen := calls()
	if len(seen) != 6 {
		t.Fatalf("calls = %+v, want three to file-store and three to message-store", seen)
	}
	for _, call := range seen {
		if call.serviceToken != "bridge-token" || call.fileStoreToken != "" {
			t.Errorf("call %+v: want the bridge's service token and no file-store token", call)
		}
		switch {
		case strings.HasPrefix(call.path, "/file-storage/"):
			if call.principalID != "" {
				t.Errorf("file-store call %+v names a principal; it acts as the operator", call)
			}
		case strings.HasPrefix(call.path, "/messages/"):
			if call.principalID != "principal_000001" {
				t.Errorf("message-store call %+v: want the record owner as X-Principal-Id", call)
			}
		default:
			t.Errorf("call %+v is outside the two stores' mounts", call)
		}
	}
}

// With none of the bridge settings the service calls the standalone stores,
// as before they existed.
func TestWithNoBridgeSettingTheStandaloneStoresAreCalled(t *testing.T) {
	bridge, err := LLMBridgeFromSettings(bridgeSettings(t, map[string]string{"MESSAGE_STORE_URL": "http://127.0.0.1:8337"}))
	if err != nil || bridge != nil {
		t.Fatalf("LLMBridgeFromSettings = %+v, %v; want nil, nil", bridge, err)
	}
	var paths []string
	var bridgeHeaders []string
	standalone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		bridgeHeaders = append(bridgeHeaders, r.Header.Get("X-LLM-Bridge-Service-Token")+r.Header.Get("X-Principal-Id"))
		w.Write([]byte(`{"id":"message_import_000001"}`))
	}))
	defer standalone.Close()
	if err := NewMessageStoreClient(standalone.URL).FileDirectMessageChannels("900", []DirectMessageChannel{{ChannelID: "300"}}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(paths, " ") != "/imports /imports/message_import_000001/batches /imports/message_import_000001/finish" || strings.Join(bridgeHeaders, "") != "" {
		t.Fatalf("paths %v, bridge headers %q", paths, bridgeHeaders)
	}
}

func TestAHalfSetOrUnusableBridgeSettingStopsTheStart(t *testing.T) {
	good := writeServiceTokenFile(t, "LLMBRIDGE_SERVICE_TOKEN=bridge-token\n", 0o600)
	cases := map[string]map[string]string{
		"address with no token file": {"DISCORD_SIGNUP_LLM_BRIDGE_URL": "http://127.0.0.1:8160", "DISCORD_SIGNUP_MESSAGE_RECORD_OWNER_PRINCIPAL_ID": "principal_000001"},
		"address with no owner":      {"DISCORD_SIGNUP_LLM_BRIDGE_URL": "http://127.0.0.1:8160", "DISCORD_SIGNUP_LLM_BRIDGE_SERVICE_TOKEN_FILE": good},
		"token file with no address": {"DISCORD_SIGNUP_LLM_BRIDGE_SERVICE_TOKEN_FILE": good},
		"owner with no address":      {"DISCORD_SIGNUP_MESSAGE_RECORD_OWNER_PRINCIPAL_ID": "principal_000001"},
		"owner that is not an id":    {"DISCORD_SIGNUP_LLM_BRIDGE_URL": "http://127.0.0.1:8160", "DISCORD_SIGNUP_LLM_BRIDGE_SERVICE_TOKEN_FILE": good, "DISCORD_SIGNUP_MESSAGE_RECORD_OWNER_PRINCIPAL_ID": "operator"},
		"token file others may read": {"DISCORD_SIGNUP_LLM_BRIDGE_URL": "http://127.0.0.1:8160", "DISCORD_SIGNUP_MESSAGE_RECORD_OWNER_PRINCIPAL_ID": "principal_000001",
			"DISCORD_SIGNUP_LLM_BRIDGE_SERVICE_TOKEN_FILE": writeServiceTokenFile(t, "LLMBRIDGE_SERVICE_TOKEN=bridge-token\n", 0o644)},
		"token file with no token": {"DISCORD_SIGNUP_LLM_BRIDGE_URL": "http://127.0.0.1:8160", "DISCORD_SIGNUP_MESSAGE_RECORD_OWNER_PRINCIPAL_ID": "principal_000001",
			"DISCORD_SIGNUP_LLM_BRIDGE_SERVICE_TOKEN_FILE": writeServiceTokenFile(t, "LLMBRIDGE_SERVICE_TOKEN=\n", 0o600)},
	}
	for name, variables := range cases {
		t.Run(name, func(t *testing.T) {
			bridge, err := LLMBridgeFromSettings(bridgeSettings(t, variables))
			if err == nil {
				t.Fatalf("LLMBridgeFromSettings = %+v, want an error", bridge)
			}
			if strings.Contains(err.Error(), "bridge-token") {
				t.Fatalf("the error carries the token: %v", err)
			}
		})
	}
}
