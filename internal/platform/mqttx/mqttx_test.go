package mqttx

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestConnectValidatesOptions(t *testing.T) {
	bad := []Options{
		{},
		{BrokerURL: "   ", ClientID: "c"},
		{BrokerURL: "tcp://127.0.0.1:1883"},
		{BrokerURL: "tcp://127.0.0.1:1883", ClientID: strings.Repeat("x", 129)},
		{BrokerURL: "tcp://127.0.0.1:1883", ClientID: "c", KeepAlive: -time.Second},
		{BrokerURL: "tcp://127.0.0.1:1883", ClientID: "c", ConnectTimeout: -time.Second},
	}
	for i, opts := range bad {
		if _, err := Connect(context.Background(), opts); apperr.KindOf(err) != apperr.KindInvalid {
			t.Errorf("case %d: err = %v, want invalid", i, err)
		}
	}
}

func TestConnectToAnUnreachableBrokerIsUnavailable(t *testing.T) {
	_, err := Connect(context.Background(), Options{
		BrokerURL:      "tcp://127.0.0.1:1",
		ClientID:       "tgs-test-unreachable",
		ConnectTimeout: 2 * time.Second,
	})
	if err == nil {
		t.Fatal("connecting to a closed port must fail")
	}
	if kind := apperr.KindOf(err); kind != apperr.KindUnavailable && kind != apperr.KindTimeout {
		t.Fatalf("kind = %v, want unavailable or timeout (err=%v)", kind, err)
	}
}

func TestConnectHonoursACanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Connect(ctx, Options{BrokerURL: "tcp://127.0.0.1:1", ClientID: "tgs-test-canceled", ConnectTimeout: 5 * time.Second})
	if err == nil {
		t.Fatal("a canceled context must stop the connection attempt")
	}
}

func TestMapError(t *testing.T) {
	if got := mapError("c", "m", context.Canceled); apperr.KindOf(got) != apperr.KindCanceled {
		t.Errorf("canceled kind = %v", apperr.KindOf(got))
	}
	if got := mapError("c", "m", context.DeadlineExceeded); apperr.KindOf(got) != apperr.KindTimeout {
		t.Errorf("deadline kind = %v", apperr.KindOf(got))
	}
}
