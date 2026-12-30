package config

import (
	"strings"
	"testing"
)

func TestToolboxConfig(t *testing.T) {
	for _, v := range []struct {
		config string
		valid  bool
	}{
		{`{}`, true},
		{`{"runtime":"docker","image":"localhost/nbco-toolbox:1"}`, true},
		{`{"runtime":"podman","image":"nbco-toolbox:v1"}`, true},
		{`{"runtime":"sh","image":"x"}`, false},
		{`{"runtime":"docker"}`, false},
		{`{"image":"x"}`, false},
		{`{"runtime":"podman","image":"--privileged"}`, false},
	} {
		_, err := Load(writeConfig(t, `{"postgres_dsn":"d","ai":{"api_key":"k","model":"m"},"toolbox":`+v.config+`}`))
		if (err == nil) != v.valid || err != nil && !strings.Contains(err.Error(), "toolbox") {
			t.Error(v.config, err)
		}
	}
}
