package replicated_app

import (
	"fmt"
	"os"
	"path"
	"testing"

	"github.com/pact-foundation/pact-go/v2/consumer"
)

var (
	pact *consumer.V2HTTPMockProvider
)

func TestMain(m *testing.M) {
	dir, _ := os.Getwd()

	pactDir := path.Join(dir, "..", "..", "pacts", "consumer")
	logDir := path.Join(dir, "..", "..", "pact_logs")

	var err error
	pact, err = consumer.NewV2Pact(consumer.MockHTTPProviderConfig{
		Consumer: "kots",
		Provider: "market-api",
		LogDir:   logDir,
		PactDir:  pactDir,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create pact: %v\n", err)
		os.Exit(1)
	}

	code := m.Run()

	os.Exit(code)
}
