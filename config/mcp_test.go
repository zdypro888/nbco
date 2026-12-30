package config

import (
	"encoding/json"
	"testing"
)

func TestMCPPolicy(t *testing.T) {
	for _, v := range []struct {
		policy string
		valid  bool
	}{
		{`{"files":"read","post":"write","script":"execute"}`, true}, {`{}`, true},
		{`null`, false}, {`[]`, false}, {`{"secret":"admin"}`, false}, {`{" foo ":"read"}`, false}, {`{"":"write"}`, false},
	} {
		c, err := Load(writeConfig(t, `{"postgres_dsn":"d","ai":{"api_key":"k","model":"m"},"mcp_servers":[{"name":"test","url":"https://example.test/mcp","tools":`+v.policy+`}]}`))
		if (err == nil) != v.valid {
			t.Error(v.policy, err)
		}
		if err == nil {
			b, err := json.Marshal(c.MCPServers[0])
			var round MCPServer
			if err != nil || json.Unmarshal(b, &round) != nil || round.Tools == nil || len(round.Tools) != len(c.MCPServers[0].Tools) {
				t.Error("allowlist lost on serialization")
			}
		}
	}
}
