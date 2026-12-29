package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
)

func TestInitConfig_MissingAndUnreadable(t *testing.T) {
	for name, tt := range map[string]struct {
		path    string
		wantErr bool
	}{
		"missing file is tolerated":   {filepath.Join(t.TempDir(), "absent.yaml"), false},
		"unreadable file is an error": {t.TempDir(), true}, // reading a directory fails
	} {
		t.Run(name, func(t *testing.T) {
			viper.Reset()
			configErr = nil
			t.Cleanup(func() { viper.Reset(); configErr = nil; cfgFile = "" })
			cfgFile = tt.path
			viper.SetConfigType("yaml")
			initConfig()
			if (configErr != nil) != tt.wantErr {
				t.Fatalf("configErr = %v, wantErr %v", configErr, tt.wantErr)
			}
			if viper.GetString("buffer.dir") == "" {
				t.Fatal("buffer.dir has no default")
			}
		})
	}
}

func TestInitConfig_ParseErrors(t *testing.T) {
	tests := []struct {
		name, body string
		wantErr    bool
	}{
		{"double-quoted Windows path is invalid YAML", `file: "C:\ProgramData\argus-agent\logs\agent.log"`, true},
		{"single-quoted Windows path", `file: 'C:\ProgramData\argus-agent\logs\agent.log'`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			viper.Reset()
			configErr = nil
			t.Cleanup(func() { viper.Reset(); configErr = nil; cfgFile = "" })

			cfgFile = filepath.Join(t.TempDir(), "agent.yaml")
			if err := os.WriteFile(cfgFile, []byte("logging:\n  "+tt.body+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			initConfig()
			if (configErr != nil) != tt.wantErr {
				t.Fatalf("configErr = %v, wantErr %v", configErr, tt.wantErr)
			}
			if tt.wantErr {
				if err := runAgent(nil, nil); err == nil {
					t.Fatal("runAgent started despite an unparseable config")
				}
			} else if got := viper.GetString("logging.file"); got != `C:\ProgramData\argus-agent\logs\agent.log` {
				t.Fatalf("logging.file = %q", got)
			}
		})
	}
}
