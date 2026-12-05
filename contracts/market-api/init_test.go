package replicated_app

import (
	"fmt"
	"os"
	"path"
	"testing"

	"github.com/pact-foundation/pact-go/v2/consumer"
	"github.com/pact-foundation/pact-go/v2/log"
)

var (
	pact *consumer.V2HTTPMockProvider
)

func TestMain(m *testing.M) {
	dir, _ := os.Getwd()

	pactDir := path.Join(dir, "..", "..", "pacts", "consumer")
	logDir := path.Join(dir, "..", "..", "pact_logs")

	if err := log.SetLogLevel("DEBUG"); err != nil {
		fmt.Fprintf(os.Stderr, "failed to set pact log level: %v\n", err)
		os.Exit(1)
	}

	mockProvider, err := consumer.NewV2Pact(consumer.MockHTTPProviderConfig{
		Consumer: "kots",
		Provider: "market-api",
		LogDir:   logDir,
		PactDir:  pactDir,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create pact mock provider: %v\n", err)
		os.Exit(1)
	}
	pact = mockProvider

	os.Exit(m.Run())
}
