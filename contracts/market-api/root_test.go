package replicated_app

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/pact-foundation/pact-go/v2/consumer"
	"github.com/pkg/errors"
)

func Test_CheckConnectivity(t *testing.T) {
	var test = func(config consumer.MockServerConfig) (err error) {
		req, err := http.NewRequest("GET", fmt.Sprintf("http://%s:%d/", config.Host, config.Port), nil)
		if err != nil {
			return errors.Wrap(err, "create request")
		}

		_, err = http.DefaultClient.Do(req)
		if err != nil {
			return errors.Wrap(err, "execute request")
		}

		return nil
	}

	pact.AddInteraction().
		Given("Empty state").
		UponReceiving("Check connectivity").
		WithRequest("GET", "/").
		WillRespondWith(200)

	if err := pact.ExecuteTest(t, test); err != nil {
		t.Fatalf("Error on Verify: %v", err)
	}
}
