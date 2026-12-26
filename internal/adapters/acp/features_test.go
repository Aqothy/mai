package acp_test

import (
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
)

//go:embed features.txt
var features string

// TestFeatures compares the list with the ACP release that the Makefile names, unstable messages included.
func TestFeatures(t *testing.T) {
	var schema struct {
		Defs map[string]struct {
			Method string `json:"x-method"`
			OneOf  []struct {
				Properties map[string]struct{ Const string }
			}
		} `json:"$defs"`
	}
	_, content := adaptertest.Published(t, "acp.json")
	if err := json.Unmarshal([]byte(content), &schema); err != nil {
		t.Fatal(err)
	}
	var published []string
	for _, def := range schema.Defs {
		if def.Method != "" {
			published = append(published, def.Method)
		}
	}
	for union, tag := range map[string]string{
		"SessionUpdate": "sessionUpdate", "ContentBlock": "type", "ToolCallContent": "type",
	} {
		for _, v := range schema.Defs[union].OneOf {
			kind := v.Properties[tag].Const
			if kind == "" {
				t.Fatalf("%s has a variant without a %s", union, tag)
			}
			published = append(published, union+"/"+kind)
		}
	}
	if err := adaptertest.Features(features, published); err != nil {
		t.Error(err)
	}
}
