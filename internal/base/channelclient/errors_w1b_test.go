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

func TestListMessagesAllowsEmptyPageWithAdvancingBeforeCursor(t *testing.T) {
	t.Parallel()

	t.Run("explicit_before_empty_page_with_advancing_cursor_allowed", func(t *testing.T) {
		t.Parallel()
		for _, before := range []string{"END", "b2"} {
			client := testClient(t, http.StatusOK, envelope([]any{}, map[string]any{
				"has_more_before": true,
				"before_cursor":   "b1",
				"has_more_after":  false,
			}, nil))
			page, err := client.ListMessages(t.Context(), MessageQuery{SessionID: "s", Before: before})
			if err != nil {
				t.Fatalf("before=%q: empty page with advancing before_cursor rejected: %v", before, err)
			}
			if !page.Pagination.HasMoreBefore || page.Pagination.BeforeCursor != "b1" {
				t.Fatalf("before=%q: unexpected pagination %+v", before, page.Pagination)
			}
		}
	})

	t.Run("explicit_before_empty_page_with_same_or_missing_cursor_still_rejected", func(t *testing.T) {
		t.Parallel()
		sameCursor := testClient(t, http.StatusOK, envelope([]any{}, map[string]any{
			"has_more_before": true,
			"before_cursor":   "b2",
			"has_more_after":  false,
		}, nil))
		if _, err := sameCursor.ListMessages(t.Context(), MessageQuery{SessionID: "s", Before: "b2"}); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("same before_cursor on empty page must be rejected, got %v", err)
		}

		endCursor := testClient(t, http.StatusOK, envelope([]any{}, map[string]any{
			"has_more_before": true,
			"before_cursor":   "END",
			"has_more_after":  false,
		}, nil))
		if _, err := endCursor.ListMessages(t.Context(), MessageQuery{SessionID: "s", Before: "b2"}); !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("END before_cursor on empty page must be rejected, got %v", err)
		}
	})
}
