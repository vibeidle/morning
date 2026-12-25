package script

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"testing"
	"testing/synctest"
)

func TestMethodLockSerializesRootsAndReleasesOnFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		engine := New()
		entered, release, second := make(chan struct{}), make(chan struct{}), make(chan struct{})
		host := hostFunc(func(_ context.Context, name string, _ jsontext.Value) (Operation, error) {
			return Operation{ReadOnly: true, Invoke: func(ctx context.Context, s *State, _ string) (jsontext.Value, error) {
				if err := engine.Lock(ctx, s, "method:directory"); err != nil {
					return nil, err
				}
				if err := engine.Lock(ctx, s, "method:directory"); err != nil {
					return nil, err
				}
				if name == "first" {
					close(entered)
					<-release
					return nil, errors.New("source failed")
				}
				close(second)
				return jsontext.Value(`true`), nil
			}}, nil
		})
		firstDone := make(chan error, 1)
		go func() {
			_, err := engine.Run(t.Context(), Request{Code: `export default function(){return morning.call('first',{})}`}, "one", host, &memoryRecords{}, DefaultLimits())
			firstDone <- err
		}()
		<-entered
		secondDone := make(chan error, 1)
		go func() {
			_, err := engine.Run(t.Context(), Request{Code: `export default function(){return morning.call('second',{})}`}, "two", host, &memoryRecords{}, DefaultLimits())
			secondDone <- err
		}()
		synctest.Wait()
		select {
		case <-second:
			t.Fatal("second root entered before the first released its lock")
		default:
		}
		close(release)
		if err := <-firstDone; err == nil {
			t.Fatal("first root must fail")
		}
		if err := <-secondDone; err != nil {
			t.Fatal(err)
		}
		<-second
		if len(engine.locks) != 0 {
			t.Fatal("method lock leaked after root failure")
		}
	})
}

func TestMethodLockCanceledWaiterDoesNotReleaseOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		engine := New()
		owner, waiter := &State{}, &State{}
		if err := engine.Lock(t.Context(), owner, "method"); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- engine.Lock(ctx, waiter, "method") }()
		synctest.Wait()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter error = %v", err)
		}
		if len(waiter.releases) != 0 || engine.locks["method"].users != 1 {
			t.Fatal("canceled waiter changed ownership")
		}
		owner.releases[0]()
		if len(engine.locks) != 0 {
			t.Fatal("canceled waiter leaked lock")
		}
	})
}
