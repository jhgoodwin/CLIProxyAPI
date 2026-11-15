package pluginhost

import (
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"testing"
)

func TestValidPluginAcceptsNativeAPIOnly(t *testing.T) {
	plugin := pluginapi.Plugin{Metadata: pluginapi.Metadata{Name: "native-only", Version: "1", Author: "test", GitHubRepository: "https://example.invalid/native"}, Capabilities: pluginapi.Capabilities{NativeAPI: &nativePluginDouble{}}}
	if !validPlugin(plugin) {
		t.Fatal("native-only plugin rejected")
	}
	plugin.Capabilities.NativeAPI = nil
	if validPlugin(plugin) {
		t.Fatal("plugin without capabilities accepted")
	}
}
