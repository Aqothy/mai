package codexapp_test

import (
	_ "embed"
	"encoding/json"
	"testing"

	"github.com/Aqothy/maiD/internal/adapter/adaptertest"
)

//go:embed features.txt
var features string

// variants are what a schema offers one of. A message is told apart by its method, an item by its type.
type variants struct {
	OneOf []struct {
		Properties struct {
			Method, Type struct{ Enum []string }
		}
	}
}

// TestFeatures compares the list with what the installed Codex says it speaks, unstable messages included.
func TestFeatures(t *testing.T) {
	var schema struct {
		Definitions struct {
			ClientRequest, ClientNotification, ServerRequest, ServerNotification variants
			V2                                                                   struct{ ThreadItem variants }
		}
	}
	_, content := adaptertest.Published(t, "codex.json")
	if err := json.Unmarshal([]byte(content), &schema); err != nil {
		t.Fatal(err)
	}
	var published []string
	all := schema.Definitions
	for _, side := range []variants{all.ClientRequest, all.ClientNotification, all.ServerRequest, all.ServerNotification} {
		for _, v := range side.OneOf {
			if len(v.Properties.Method.Enum) != 1 {
				t.Fatal("a message has no method")
			}
			published = append(published, v.Properties.Method.Enum[0])
		}
	}
	for _, v := range all.V2.ThreadItem.OneOf {
		if len(v.Properties.Type.Enum) != 1 {
			t.Fatal("an item has no type")
		}
		published = append(published, "ThreadItem/"+v.Properties.Type.Enum[0])
	}
	if err := adaptertest.Features(features, published); err != nil {
		t.Error(err)
	}
}
