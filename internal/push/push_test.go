package push

import (
	"context"
	"errors"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func TestErrorClassification(t *testing.T) {
	if !IsTokenInvalid(TokenInvalid()) || IsTokenInvalid(Rejected("x")) || IsTokenInvalid(nil) {
		t.Error("IsTokenInvalid() is wrong")
	}
	if Retryable(TokenInvalid()) || Retryable(Rejected("x")) || Retryable(nil) {
		t.Error("permanent errors and nil must not be retryable")
	}

	transient := []error{
		apperr.New(apperr.KindUnavailable, "push_unavailable", "down"),
		apperr.New(apperr.KindInternal, "push_credentials_invalid", "bad credentials"),
		context.Canceled,
		errors.New("something else"),
	}
	for _, err := range transient {
		if !Retryable(err) {
			t.Errorf("%v must be retryable", err)
		}
	}

	if apperr.KindOf(TokenInvalid()) != apperr.KindNotFound || apperr.KindOf(Rejected("x")) != apperr.KindInvalid {
		t.Error("unexpected error kinds")
	}
}
