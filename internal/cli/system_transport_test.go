package cli

import (
	"bytes"
	"os"
	"testing"
)

func TestSystemTransportMatchesSDK(t *testing.T) {
	for _, file := range []string{"client.go", "fixture.go"} {
		source, e := os.ReadFile("../../../app-sdk/agentsystem/transport/" + file)
		if os.IsNotExist(e) {
			t.Skip("standalone CLI checkout")
		}
		if e != nil {
			t.Fatal(e)
		}
		generated, e := os.ReadFile("transport/" + file)
		if e != nil || !bytes.Equal(source, generated) {
			t.Fatal("sync SDK transport with go generate ./internal/cli")
		}
	}
}
