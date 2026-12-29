package channelclient

import (
	"encoding/json/jsontext"
	"net/http"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestSafeDataWhitelistsRetryAfterSeconds(t *testing.T) {
	t.Parallel()

	t.Run("integer_retry_after_retained", func(t *testing.T) {
		t.Parallel()
		err := RemoteHTTPError(
			http.StatusServiceUnavailable,
			"common.unavailable",
			jsontext.Value(`{"reason":"rate_limited","retryAfterSeconds":30,"secret":"drop_me"}`),
			"flood wait",
		)
		if !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("err = %v, want ErrUnavailable", err)
		}
		remote, ok := errors.AsType[*RemoteError](err)
		if !ok {
			t.Fatalf("expected *RemoteError, got %T (%v)", err, err)
		}
		data := remote.Data()
		if got, ok := data["retryAfterSeconds"]; !ok || got != int64(30) {
			t.Fatalf("retryAfterSeconds = %#v (ok=%v), want int64(30); full data=%#v", got, ok, data)
		}
		if _, leaked := data["secret"]; leaked {
			t.Fatalf("secret field leaked in safeData: %#v", data)
		}
	})

	t.Run("fractional_and_zero_and_invalid_retry_after", func(t *testing.T) {
		t.Parallel()
		gotFrac := safeData(jsontext.Value(`{"retryAfterSeconds":1.5}`))
		if gotFrac == nil || gotFrac["retryAfterSeconds"] != int64(2) {
			t.Fatalf("fractional retryAfterSeconds = %#v, want int64(2)", gotFrac)
		}
		gotZero := safeData(jsontext.Value(`{"retryAfterSeconds":0}`))
		if gotZero == nil || gotZero["retryAfterSeconds"] != int64(0) {
			t.Fatalf("zero retryAfterSeconds = %#v, want int64(0)", gotZero)
		}
		if gotNeg := safeData(jsontext.Value(`{"retryAfterSeconds":-5}`)); gotNeg != nil {
			t.Fatalf("negative retryAfterSeconds should be dropped, got %#v", gotNeg)
		}
		if gotStr := safeData(jsontext.Value(`{"retryAfterSeconds":"30"}`)); gotStr != nil {
			t.Fatalf("string retryAfterSeconds should be dropped, got %#v", gotStr)
		}
	})
}
