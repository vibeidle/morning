package script

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type hostFunc func(context.Context, string, jsontext.Value) (Operation, error)

func (f hostFunc) Resolve(ctx context.Context, n string, a jsontext.Value) (Operation, error) {
	return f(ctx, n, a)
}

type memoryRecords struct {
	mu   sync.Mutex
	rows map[string]model.Record
	fail bool
}

func (r *memoryRecords) Save(_ context.Context, row model.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail {
		return errors.ErrUnavailable
	}
	if r.rows == nil {
		r.rows = map[string]model.Record{}
	}
	r.rows[row.ID] = row
	return nil
}
func op(readOnly bool, output string, err error) Operation {
	return Operation{ReadOnly: readOnly, Invoke: func(context.Context, *State, string) (jsontext.Value, error) { return jsontext.Value(output), err }}
}
func run(t *testing.T, code string, host Host) (Result, *memoryRecords, error) {
	t.Helper()
	records := &memoryRecords{}
	result, err := New().Run(t.Context(), Request{Filename: "method.ts", Code: code}, "principal:test", host, records, DefaultLimits())
	return result, records, err
}

func TestRunOwnedModelSlots(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		entered := make(chan string, 11)
		release := make(chan struct{}, 11)
		write := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		host := hostFunc(func(_ context.Context, name string, args jsontext.Value) (Operation, error) {
			return Operation{ReadOnly: true, Invoke: func(ctx context.Context, state *State, parent string) (jsontext.Value, error) {
				entered <- string(args)
				if strings.Contains(string(args), `"prompt":"0"`) {
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-write:
					}
					_, err := state.Perform(ctx, parent, "write", jsontext.Value(`{}`), op(false, `true`, nil))
					return args, err
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-release:
					return args, nil
				}
			}}, nil
		})
		records := &memoryRecords{}
		done := make(chan error, 1)
		go func() {
			_, err := New().Run(ctx, Request{Installed: true, RunOwned: true, Code: `export default ()=>Promise.all(Array.from({length:11},(_,i)=>morning.llm.generate({parallel:true,prompt:String(i)})))`}, "fixture", host, records, DefaultLimits())
			done <- err
		}()
		synctest.Wait()
		if len(entered) != 10 {
			t.Fatalf("model calls in flight: %d, want 10", len(entered))
		}
		close(write)
		synctest.Wait()
		if len(entered) != 11 {
			t.Fatalf("model calls admitted after release: %d", len(entered))
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if len(records.rows) != 13 {
			t.Fatalf("receipt rows %d", len(records.rows))
		}
		seen := map[string]bool{}
		for _, row := range records.rows {
			if row.Name == "llm.generate" {
				if row.Input != row.Output || row.Status != "succeeded" || row.StartedAt.IsZero() || row.FinishedAt.Before(row.StartedAt) || row.WriteAttempted != strings.Contains(row.Input, `"prompt":"0"`) || seen[row.Input] {
					t.Fatalf("wrong model receipt %+v", row)
				}
				seen[row.Input] = true
			} else if !row.WriteAttempted {
				t.Fatalf("missing write effect: %+v", row)
			}
		}
		if len(seen) != 11 {
			t.Fatalf("individual results %d", len(seen))
		}
	})
}

func TestOrdinaryScriptAndHookDeadline(t *testing.T) {
	t.Parallel()
	for _, hook := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			host := hostFunc(func(ctx context.Context, _ string, _ jsontext.Value) (Operation, error) {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) != 240*time.Second {
					t.Errorf("hook=%t deadline %s", hook, time.Until(deadline))
				}
				return op(true, `1`, nil), nil
			})
			req := Request{Code: `export default ()=>morning.call('read',{})`}
			var err error
			if hook {
				_, err = New().RunHook(t.Context(), req, host, &memoryRecords{})
			} else {
				_, err = New().Run(t.Context(), req, "fixture", host, &memoryRecords{}, DefaultLimits())
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRunOwnedStall(t *testing.T) {
	t.Parallel()
	for _, code := range []string{`export default ()=>{for(;;){}}`, `export default ()=>new Promise(()=>{})`} {
		engine := New()
		ctx, cancel := context.WithTimeout(WithStallThreshold(t.Context(), 20*time.Millisecond), 3*time.Second)
		_, err := engine.Run(ctx, Request{Installed: true, RunOwned: true, Code: code}, "fixture", nil, &memoryRecords{}, DefaultLimits())
		cancel()
		if err == nil || !strings.Contains(err.Error(), "stalled") {
			t.Fatalf("idle worker: %v", err)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		engine := New()
		host := hostFunc(func(context.Context, string, jsontext.Value) (Operation, error) {
			return Operation{ReadOnly: true, Invoke: func(ctx context.Context, _ *State, _ string) (jsontext.Value, error) {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(2 * time.Second):
					return jsontext.Value("42"), nil
				}
			}}, nil
		})
		result, err := engine.Run(WithStallThreshold(t.Context(), time.Second), Request{Installed: true, RunOwned: true, Code: `export default ()=>{for(let i=0;i<3;i++)morning.call('read',{});return 42}`}, "fixture", host, &memoryRecords{}, DefaultLimits())
		if err != nil || string(result.Output) != "42" {
			t.Fatalf("progressing worker: %s %v", result.Output, err)
		}
	})
}

func TestInstalledDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		installed       bool
		runOwned        bool
		parent, elapsed time.Duration
	}{
		{"long caller", true, false, 300 * time.Second, 245 * time.Second},
		{"cancel only", true, false, 0, 240 * time.Second},
		{"Chat turn", true, false, 60 * time.Second, 60 * time.Second},
		{"temporary script", false, false, 300 * time.Second, 240 * time.Second},
		{"background", true, true, 1800 * time.Second, 245 * time.Second},
		{"limited Run", true, true, 90 * time.Second, 90 * time.Second},
		{"unlimited Run", true, true, 0, 245 * time.Second},
		{"user run-owned script", false, true, 0, 245 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				if tc.parent > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.parent)
					defer cancel()
				}
				host := hostFunc(func(context.Context, string, jsontext.Value) (Operation, error) {
					return Operation{ReadOnly: true, Invoke: func(ctx context.Context, _ *State, _ string) (jsontext.Value, error) {
						select {
						case <-ctx.Done():
							return nil, ctx.Err()
						case <-time.After(245 * time.Second):
							return jsontext.Value(`42`), nil
						}
					}}, nil
				})
				start := time.Now()
				out, err := New().Run(ctx, Request{Installed: tc.installed, RunOwned: tc.runOwned, Code: `export default () => morning.call('wait',{})`}, "test", host, &memoryRecords{}, DefaultLimits())
				if time.Since(start) != tc.elapsed {
					t.Fatalf("elapsed %s, error %v", time.Since(start), err)
				}
				if tc.elapsed == 245*time.Second {
					if err != nil || string(out.Output) != "42" {
						t.Fatalf("output %s, error %v", out.Output, err)
					}
				} else if errors.Describe(err).Code != "common.deadline_exceeded" {
					t.Fatalf("deadline error = %v", err)
				}
			})
		})
	}
}
func TestRuntimeJSONIsolationAndTypes(t *testing.T) {
	t.Parallel()
	host := hostFunc(func(_ context.Context, name string, raw jsontext.Value) (Operation, error) {
		if name != "list" || string(raw) != `{"limit":2}` {
			t.Errorf("call = %s %s", name, raw)
		}
		return op(true, `{"items":[{"id":9007199254740993,"active":false},{"id":42,"active":true}],"nullable":null}`, nil), nil
	})
	code := `export default async function(input: unknown) { const rows = await morning.call('list',{limit:2}); return {items:rows.items.filter(x=>!x.active),nullable:rows.nullable,globals:[typeof process,typeof fetch,typeof require,typeof Go]}; }`
	result, records, err := run(t, code, host)
	if err != nil || string(result.Output) != `{"items":[{"id":"9007199254740993","active":false}],"nullable":null,"globals":["undefined","undefined","undefined","undefined"]}` || result.WriteAttempted {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	for _, r := range records.rows {
		if r.Name == "list" && (!strings.Contains(r.Output, `"active":true`) || r.ParentID != result.ReceiptID) {
			t.Fatalf("full receipt lost: %+v", r)
		}
	}
	engine := New()
	for range 2 {
		r, err := engine.Run(t.Context(), Request{Code: `export default function(){globalThis.count=(globalThis.count||0)+1;return count}`}, "test", host, &memoryRecords{}, DefaultLimits())
		if err != nil || string(r.Output) != "1" {
			t.Fatalf("VM state leaked: %s %v", r.Output, err)
		}
	}
}
func TestRuntimeStickyWritesAndPartialReceipts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, output string
		failure            error
		write              bool
	}{
		{"caught_after_success", `morning.call('write',{});try{throw Error("later")}catch(e){}return "done"`, `{"written":1}`, nil, true},
		{"partial_inspection", `const r=morning.call('write',{});return r.failed[0]`, `{"written":1,"failed":["second"]}`, nil, true},
		{"timeout_cannot_be_caught", `try{morning.call('write',{})}catch(e){}morning.call('later',{});return "unsafe"`, `{"possibleDelivery":true}`, context.DeadlineExceeded, true},
		{"validation_correction", `try{morning.call('write',{})}catch(e){}return "corrected"`, ``, agenttool.Correctable(errors.ErrInvalidArgument), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			later := false
			host := hostFunc(func(_ context.Context, n string, _ jsontext.Value) (Operation, error) {
				if n == "later" {
					later = true
					return op(false, `{}`, nil), nil
				}
				return op(false, tc.output, tc.failure), nil
			})
			r, records, err := run(t, `export default function(){`+tc.body+`}`, host)
			if r.WriteAttempted != tc.write {
				t.Fatalf("write receipt=%+v err=%v", r, err)
			}
			if errors.Is(tc.failure, context.DeadlineExceeded) {
				if !errors.Is(err, context.DeadlineExceeded) || later {
					t.Fatalf("timeout swallowed: %+v %v later=%v", r, err, later)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, saved := range records.rows {
				if saved.Name == "write" {
					found = true
					if saved.Output != tc.output {
						t.Fatal("partial receipt lost", saved)
					}
				}
			}
			if !found {
				t.Fatal("write audit missing")
			}
		})
	}
}
func TestRuntimeRevocationAuditAndCancellationCannotBeCaught(t *testing.T) {
	t.Parallel()
	for _, failure := range []error{errors.ErrPermissionDenied, errors.ErrUnauthenticated, errors.ErrInternal, errors.ErrNotFound, context.Canceled} {
		later := false
		host := hostFunc(func(_ context.Context, n string, _ jsontext.Value) (Operation, error) {
			if n == "later" {
				later = true
			}
			return op(true, `{}`, failure), nil
		})
		_, _, err := run(t, `export default function(){try{morning.call('read',{})}catch(e){}return morning.call('later',{})}`, host)
		if !errors.Is(err, failure) || agenttool.IsCorrectable(err) || later {
			t.Fatalf("fatal failure swallowed: %v later=%v", err, later)
		}
	}
	records := &memoryRecords{}
	later := false
	host := hostFunc(func(_ context.Context, n string, _ jsontext.Value) (Operation, error) {
		return Operation{ReadOnly: true, Invoke: func(context.Context, *State, string) (jsontext.Value, error) {
			if n == "first" {
				records.fail = true
			} else {
				later = true
			}
			return jsontext.Value(`{"full":true}`), nil
		}}, nil
	})
	_, err := New().Run(t.Context(), Request{Code: `export default function(){try{morning.call('first',{})}catch(e){}return morning.call('later',{})}`}, "test", host, records, DefaultLimits())
	if !errors.Is(err, errors.ErrInternal) || later {
		t.Fatalf("audit failure swallowed: %v later=%v", err, later)
	}
}
func TestRuntimeBlockedHostCancellationJoinsAndStopsWrites(t *testing.T) {
	t.Parallel()
	entered, exited := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	later := false
	host := hostFunc(func(_ context.Context, n string, _ jsontext.Value) (Operation, error) {
		if n == "write" {
			later = true
			return op(false, `{}`, nil), nil
		}
		return Operation{ReadOnly: true, Invoke: func(ctx context.Context, _ *State, _ string) (jsontext.Value, error) {
			close(entered)
			<-ctx.Done()
			close(exited)
			return nil, ctx.Err()
		}}, nil
	})
	done := make(chan error, 1)
	records := &memoryRecords{}
	go func() {
		_, err := New().Run(ctx, Request{Code: `export default function(){try{morning.call('block',{})}catch(e){}return morning.call('write',{})}`}, "test", host, records, DefaultLimits())
		done <- err
	}()
	<-entered
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-exited:
	default:
		t.Fatal("host detached")
	}
	if later {
		t.Fatal("write ran after cancellation")
	}
	for _, row := range records.rows {
		if row.Status != "canceled" || row.Error != errors.ErrCanceled.Error() {
			t.Errorf("canceled %s receipt: %s, %q", row.Name, row.Status, row.Error)
		}
	}
}

func TestRuntimeWriteFailureAtDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		storageErr := errors.ErrUnavailable.New("Storage write failed")
		host := hostFunc(func(context.Context, string, jsontext.Value) (Operation, error) {
			return Operation{Invoke: func(ctx context.Context, _ *State, _ string) (jsontext.Value, error) {
				<-ctx.Done()
				return nil, errors.Join(storageErr, ctx.Err())
			}}, nil
		})
		result, records, err := run(t, `export default () => morning.call('write',{})`, host)
		if !errors.Is(err, storageErr) || !errors.Is(err, context.DeadlineExceeded) || errors.Describe(err).Code != "common.internal" {
			t.Fatalf("lost composite write failure: %v", err)
		}
		if !result.WriteAttempted || !strings.Contains(strings.Join(result.Limitations, " "), "A write may have taken effect") {
			t.Fatalf("missing unknown-write notice: %+v", result)
		}
		if len(records.rows) != 2 {
			t.Fatalf("want script and write receipts, got %d", len(records.rows))
		}
		for _, row := range records.rows {
			if !row.WriteAttempted || row.Status != "failed" || row.Error != errors.ErrInternal.Error() {
				t.Errorf("lost write uncertainty in %s receipt: %+v", row.Name, row)
			}
		}
	})
}
func TestRuntimeNestedBudgetDoesNotReset(t *testing.T) {
	t.Parallel()
	e := New()
	wrote := false
	host := hostFunc(func(_ context.Context, n string, _ jsontext.Value) (Operation, error) {
		if n == "nested" {
			return Operation{ReadOnly: true, Invoke: func(ctx context.Context, s *State, parent string) (jsontext.Value, error) {
				return e.Evaluate(ctx, s, parent, Request{Code: `export default function(){morning.call('read',{});return morning.call('write',{})}`})
			}}, nil
		}
		if n == "write" {
			wrote = true
			return op(false, `{}`, nil), nil
		}
		return op(true, `[]`, nil), nil
	})
	limits := DefaultLimits()
	limits.ReadBytes = 3
	r, err := e.Run(t.Context(), Request{Code: `export default function(){morning.call('read',{});try{morning.call('nested',{})}catch(e){}return morning.call('write',{})}`}, "test", host, &memoryRecords{}, limits)
	if !errors.Is(err, errors.ErrResourceExhausted) || wrote || r.WriteAttempted {
		t.Fatalf("nested reset: %+v %v wrote=%v", r, err, wrote)
	}
}

func TestRuntimeHostResultReadBudget(t *testing.T) {
	t.Parallel()
	engine := New()
	limits := DefaultLimits()
	limits.ReadBytes = 256
	page := `"` + strings.Repeat("x", limits.ReadBytes/2-2) + `"`
	host := hostFunc(func(_ context.Context, name string, _ jsontext.Value) (Operation, error) {
		switch name {
		case "page":
			return op(true, page, nil), nil
		case "read":
			return op(true, `[42]`, nil), nil
		case "writeWithData":
			return op(false, `{"requestID":"opaque","status":"committed","atomicity":"batch","committed":true,"items":[]}`, nil), nil
		case "nested":
			return Operation{Script: true, Invoke: func(ctx context.Context, state *State, parent string) (jsontext.Value, error) {
				return engine.Evaluate(ctx, state, parent, Request{Code: `export default () => [42]`})
			}}, nil
		default:
			return Operation{}, errors.ErrNotFound
		}
	})
	for _, name := range []string{"", "read", "writeWithData", "nested"} {
		body := `morning.call('page',{}); morning.call('page',{});`
		if name != "" {
			body += `morning.call('` + name + `',{});`
		}
		result, err := engine.Run(t.Context(), Request{Code: `export default () => {` + body + ` return 0; }`}, "fixture", host, &memoryRecords{}, limits)
		if name == "" {
			if err != nil || string(result.Output) != "0" {
				t.Fatalf("exactly %d bytes of host results: %s, %v", limits.ReadBytes, result.Output, err)
			}
		} else if !errors.Is(err, errors.ErrResourceExhausted) || !strings.Contains(err.Error(), "Script budget exhausted: read bytes") {
			t.Errorf("%s returning data after %d bytes of reads: %v", name, limits.ReadBytes, err)
		}
	}
}

func TestRuntimeMalformedFileAndNumericBoundary(t *testing.T) {
	t.Parallel()
	e := New()
	host := hostFunc(func(context.Context, string, jsontext.Value) (Operation, error) { return op(true, `null`, nil), nil })
	_, err := e.Run(t.Context(), Request{Filename: "local.ts", Code: "export default function(input: number) {\n return (\n}"}, "test", host, &memoryRecords{}, DefaultLimits())
	if err == nil || !strings.Contains(err.Error(), "local.ts:3:") {
		t.Fatalf("missing source location: %v", err)
	}
	r, err := e.Run(t.Context(), Request{Filename: "local.ts", Code: "export default function(input: number) { return input+1 }", Input: jsontext.Value("41")}, "test", host, &memoryRecords{}, DefaultLimits())
	if err != nil || string(r.Output) != "42" {
		t.Fatal(r, err)
	}
	for _, raw := range []string{`9007199254740992`, `-9007199254740992`, `9.007199254740992e15`, `{} {}`} {
		if _, err := JSON([]byte(raw), false); err == nil {
			t.Fatal("unsafe input", raw)
		}
	}
	for _, raw := range []string{`9007199254740991`, `-9007199254740991`, `"9007199254740993"`, `false`, `null`, `0.5`} {
		if _, err := JSON([]byte(raw), false); err != nil {
			t.Fatal(raw, err)
		}
	}
}
func TestRuntimePureLoopDeadline(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := New().Run(ctx, Request{Code: `export default function(){try{for(;;){}}catch(e){return "escaped"}}`}, "test", nil, &memoryRecords{}, DefaultLimits())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}
func TestRuntimeLargeAllocation(t *testing.T) {
	const code = `export default () => {
		const pieces = Array.from({length:64}, (_, index) => String.fromCharCode(32 + index).repeat(1024).repeat(1024))
		return pieces.reduce((bytes, piece) => bytes + piece.length, 0)
	}`
	for _, entry := range []string{"execute", "worker"} {
		t.Run(entry, func(t *testing.T) {
			worker := entry == "worker"
			result, err := New().Run(t.Context(), Request{Code: code, Installed: worker, RunOwned: worker}, "test", nil, &memoryRecords{}, DefaultLimits())
			if err != nil || string(result.Output) != "67108864" {
				t.Fatalf("retained bytes %s: %v", result.Output, err)
			}
		})
	}
}
func TestRuntimeReadOnlyTransientPreservesRetryClassification(t *testing.T) {
	t.Parallel()
	host := hostFunc(func(_ context.Context, n string, _ jsontext.Value) (Operation, error) {
		if n == "generate" {
			return op(true, `null`, llm.ErrTransient), nil
		}
		return op(true, `[1,2,3]`, nil), nil
	})
	r, _, err := run(t, `export default function(){morning.call('list',{}).filter(x=>x>1);return morning.call('generate',{})}`, host)
	if !errors.Is(err, llm.ErrTransient) || r.WriteAttempted {
		t.Fatal(r, err)
	}
}
func TestRuntimePayloadBudgets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		limits Limits
		code   string
		writes int
	}{
		{"read", DefaultLimits(), `morning.call('read',{});return morning.call('read',{})`, 0},
		{"input", DefaultLimits(), `return morning.call('write',{value:"x".repeat(1024).repeat(1024)})`, 0},
		{"write", Limits{ReadBytes: 100, WriteBytes: 3, OutputBytes: 100, DeadlineSeconds: 1}, `morning.call('write',{});return morning.call('write',{})`, 1},
		{"output", Limits{ReadBytes: 100, WriteBytes: 100, OutputBytes: 2, DeadlineSeconds: 1}, `return "large"`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := []string{}
			h := hostFunc(func(_ context.Context, n string, a jsontext.Value) (Operation, error) {
				return Operation{ReadOnly: n == "read", Invoke: func(context.Context, *State, string) (jsontext.Value, error) {
					if n == "write" {
						writes = append(writes, string(a))
					}
					if n == "read" {
						return jsontext.Value(`"` + strings.Repeat("x", 2<<20) + `"`), nil
					}
					return jsontext.Value(`[1,2]`), nil
				}}, nil
			})
			_, err := New().Run(t.Context(), Request{Code: `export default function(){` + tc.code + `}`}, "test", h, &memoryRecords{}, tc.limits)
			if !errors.Is(err, errors.ErrResourceExhausted) || !strings.Contains(err.Error(), "Script budget exhausted: "+tc.name+" bytes") || len(writes) != tc.writes {
				t.Fatal(err, writes)
			}
		})
	}
}

// Keep a fixed expectation for the JSON argument path, including raw patch text.
func TestRuntimeRawString(t *testing.T) {
	t.Parallel()
	const patch = "*** Begin Patch\nquote \" \\ 中文\n*** End Patch"
	input, err := json.Marshal(patch)
	if err != nil {
		t.Fatal(err)
	}
	h := hostFunc(func(_ context.Context, _ string, a jsontext.Value) (Operation, error) {
		var got string
		if err := json.Unmarshal(a, &got); err != nil || got != patch {
			t.Fatal(got, err)
		}
		return op(false, `{"applied":true}`, nil), nil
	})
	r, err := New().Run(t.Context(), Request{Code: `export default input=>morning.call("raw",input)`, Input: input}, "test", h, &memoryRecords{}, DefaultLimits())
	if err != nil || !r.WriteAttempted || string(r.Output) != `{"applied":true}` {
		t.Fatal(r, err)
	}
}

func TestRuntimeCloseJoinsActiveHostCalls(t *testing.T) {
	t.Parallel()
	e := New()
	entered, exited := make(chan struct{}), make(chan struct{})
	h := hostFunc(func(context.Context, string, jsontext.Value) (Operation, error) {
		return Operation{ReadOnly: true, Invoke: func(ctx context.Context, _ *State, _ string) (jsontext.Value, error) {
			close(entered)
			<-ctx.Done()
			close(exited)
			return nil, ctx.Err()
		}}, nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := e.Run(t.Context(), Request{Code: `export default ()=>morning.call('read',{})`}, "test", h, &memoryRecords{}, DefaultLimits())
		done <- err
	}()
	<-entered
	e.Close()
	select {
	case <-exited:
	default:
		t.Fatal("Close left a live host call")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := e.Run(t.Context(), Request{Code: `export default ()=>1`}, "test", h, &memoryRecords{}, DefaultLimits()); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatal("closed runtime accepted input", err)
	}
}

func TestRuntimeAuditFailureCannotBecomeSafeTransientRetry(t *testing.T) {
	t.Parallel()
	records := &memoryRecords{}
	h := hostFunc(func(context.Context, string, jsontext.Value) (Operation, error) {
		return Operation{ReadOnly: true, Invoke: func(context.Context, *State, string) (jsontext.Value, error) {
			records.fail = true
			return nil, llm.ErrTransient
		}}, nil
	})
	_, err := New().Run(t.Context(), Request{Code: `export default ()=>morning.call('generate',{})`}, "test", h, records, DefaultLimits())
	if !errors.Is(err, errors.ErrInternal) {
		t.Fatal("audit failure hidden behind transient model failure", err)
	}
}

func TestRuntimeNestedOutputBudget(t *testing.T) {
	t.Parallel()
	e := New()
	limits := DefaultLimits()
	limits.OutputBytes = 8
	h := hostFunc(func(context.Context, string, jsontext.Value) (Operation, error) {
		return Operation{ReadOnly: true, Invoke: func(ctx context.Context, s *State, parent string) (jsontext.Value, error) {
			return e.Evaluate(ctx, s, parent, Request{Code: `export default ()=>"12345"`})
		}}, nil
	})
	_, err := e.Run(t.Context(), Request{Code: `export default ()=>morning.call('nested',{})`}, "test", h, &memoryRecords{}, limits)
	if !errors.Is(err, errors.ErrResourceExhausted) {
		t.Fatal("nested output budget reset", err)
	}
}

func TestRuntimeHostPanicRetainsUnknownWrite(t *testing.T) {
	t.Parallel()
	h := hostFunc(func(context.Context, string, jsontext.Value) (Operation, error) {
		return Operation{Invoke: func(context.Context, *State, string) (jsontext.Value, error) {
			panic("host interrupted after accepting write")
		}}, nil
	})
	r, records, err := run(t, `export default function(){try{return morning.call('write',{})}catch(e){return "caught"}}`, h)
	if err == nil || agenttool.IsCorrectable(err) || !r.WriteAttempted {
		t.Fatal("unknown host write cleared", r, err)
	}
	found := false
	for _, record := range records.rows {
		if record.Name == "write" {
			found = record.WriteAttempted && record.Status == "running"
		}
	}
	if !found {
		t.Fatal("unknown write receipt missing")
	}
}

func TestRuntimeRejectedBudgetCallHasReceipt(t *testing.T) {
	t.Parallel()
	limits := DefaultLimits()
	limits.WriteBytes = 2
	records := &memoryRecords{}
	h := hostFunc(func(context.Context, string, jsontext.Value) (Operation, error) { return op(true, `null`, nil), nil })
	r, err := New().Run(t.Context(), Request{Code: `export default function(){morning.call('read',{});return morning.call('write',{value:42})}`}, "test", h, records, limits)
	if !errors.Is(err, errors.ErrResourceExhausted) {
		t.Fatal(err)
	}
	found := false
	for _, record := range records.rows {
		if record.Name == "write" {
			found = record.ParentID == r.ReceiptID && record.Input == `{"value":42}` && record.Status == "failed" && !record.WriteAttempted
		}
	}
	if !found {
		t.Fatal("rejected inner call lost its receipt")
	}
}

func TestRuntimeFormatErrorIsCorrectable(t *testing.T) {
	t.Parallel()
	records := &memoryRecords{}
	result, err := New().Run(t.Context(), Request{Filename: "probe.js", Code: "return 37;"}, "test", nil, records, DefaultLimits())
	if !agenttool.IsCorrectable(err) || errors.Describe(err).Kind != errors.InvalidArgument || !strings.Contains(errors.Describe(err).Text(), "probe.js:1:1") {
		t.Fatalf("format error is not actionable and correctable: %v", err)
	}
	if result.WriteAttempted || len(records.rows) != 1 || records.rows[result.ReceiptID].Status != "failed" {
		t.Fatalf("format failure receipt: %+v %+v", result, records.rows)
	}
}

func TestRuntimeScriptFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, code, detail string }{
		{"commonjs", `module.exports = async () => 37;`, "default function"},
		{"output", `export default () => ({requestID: morning.requestID})`, "$.requestID"},
		{"load", `throw Error("load failed"); export default () => 37`, "probe.js:1:"},
		{"throw", `export default () => { throw Error("call failed") }`, "probe.js:1:"},
		{"async_throw", `export default async () => { throw Error("async failed") }`, "probe.js:1:"},
		{"primitive_throw", `export default () => { throw 37 }`, "probe.js"},
		{"not_callable", `export default 37`, "default function"},
		{"import", `import x from "unavailable"; export default () => x`, "imports"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := &memoryRecords{}
			result, err := New().Run(t.Context(), Request{Filename: "probe.js", Code: tc.code}, "test", nil, records, DefaultLimits())
			if !agenttool.IsCorrectable(err) || errors.Describe(err).Kind != errors.InvalidArgument {
				t.Fatalf("script failure is not correctable invalid argument: %v", err)
			}
			text := errors.Describe(err).Text()
			if !strings.Contains(text, tc.detail) || !strings.Contains(text, "export a default function returning JSON") {
				t.Fatalf("missing correction detail: %s", text)
			}
			if result.WriteAttempted || len(records.rows) != 1 || records.rows[result.ReceiptID].Status != "failed" {
				t.Fatalf("script failure receipt: %+v %+v", result, records.rows)
			}
		})
	}
}

func TestRuntimeScriptFailuresAfterWriteStayFatal(t *testing.T) {
	t.Parallel()
	for _, code := range []string{
		`export default () => { morning.call('write',{}); throw Error("after write") }`,
		`export default async () => { morning.call('write',{}); throw Error("after write") }`,
		`export default () => { morning.call('write',{}); return {bad: morning.requestID} }`,
		`morning.call('write',{}); throw Error("load after write"); export default () => 37`,
		`export default () => { morning.call('write',{}); return morning.call('nested',{}) }`,
	} {
		t.Run(code, func(t *testing.T) {
			writes := 0
			e := New()
			host := hostFunc(func(_ context.Context, name string, _ jsontext.Value) (Operation, error) {
				if name == "nested" {
					return Operation{ReadOnly: true, Invoke: func(ctx context.Context, s *State, parent string) (jsontext.Value, error) {
						return e.Evaluate(ctx, s, parent, Request{Code: "return 37;"})
					}}, nil
				}
				return Operation{Invoke: func(context.Context, *State, string) (jsontext.Value, error) {
					writes++
					return jsontext.Value(`null`), nil
				}}, nil
			})
			records := &memoryRecords{}
			result, err := e.Run(t.Context(), Request{Filename: "probe.js", Code: code}, "test", host, records, DefaultLimits())
			if err == nil || agenttool.IsCorrectable(err) || !result.WriteAttempted || writes != 1 || len(result.Limitations) != 1 {
				t.Fatalf("write failure became retryable: %+v err=%v writes=%d", result, err, writes)
			}
			if row := records.rows[result.ReceiptID]; row.Status != "failed" || !row.WriteAttempted {
				t.Fatalf("write failure receipt: %+v", row)
			}
		})
	}
}

type failedFinalRecords struct{ memoryRecords }

func (r *failedFinalRecords) Save(ctx context.Context, row model.Record) error {
	if row.Status == "failed" {
		return errors.ErrUnavailable
	}
	return r.memoryRecords.Save(ctx, row)
}

func TestRuntimeScriptErrorWithAuditFailureStaysInternal(t *testing.T) {
	t.Parallel()
	result, err := New().Run(t.Context(), Request{Filename: "probe.js", Code: "return 37;"}, "test", nil, &failedFinalRecords{}, DefaultLimits())
	if err == nil || agenttool.IsCorrectable(err) || errors.Describe(err).Kind != errors.Internal || result.WriteAttempted {
		t.Fatalf("mixed script/audit error became correctable: %+v %v", result, err)
	}
}

func TestExecuteRetainsSourceLimit(t *testing.T) {
	t.Parallel()
	code := `export default () => "large function";` + strings.Repeat("\n// padding", 7000)
	result, _, err := run(t, code, nil)
	if err == nil || !strings.Contains(err.Error(), "64 KiB") || string(result.Output) == `"large function"` {
		t.Fatalf("execute accepted large source: %+v %v", result, err)
	}
	engine := New()
	defer engine.Close()
	result, err = engine.Run(t.Context(), Request{Installed: true, Code: code}, "fixture", nil, &memoryRecords{}, DefaultLimits())
	if err != nil || string(result.Output) != `"large function"` {
		t.Fatalf("installed function limit was not removed: %+v %v", result, err)
	}
}

func TestValidateSourceRejectsImportsAndMatchesEvaluate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, filename, code string
	}{
		{"default_import", "probe.js", `import x from "foo"; export default function(){ return x }`},
		{"side_effect_import", "probe.js", `import "foo"; export default () => 1`},
		{"ts_import", "probe.ts", `import { a } from "foo"; export default function(): number { return a }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateSource(t.Context(), tc.filename, tc.code)
			if err == nil || !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("ValidateSource(%s) = %v, want ErrInvalidArgument", tc.name, err)
			}
			if !strings.Contains(strings.ToLower(err.Error()), "import") {
				t.Fatalf("ValidateSource(%s) = %v, want module import rejection", tc.name, err)
			}
		})
	}
	if err := ValidateSource(t.Context(), "ok.ts", `export default function(x: number){ return x + 1 }`); err != nil {
		t.Fatalf("ValidateSource valid ts: %v", err)
	}
	r, _, err := run(t, `export default function(){ return 42 }`, nil)
	if err != nil || string(r.Output) != "42" {
		t.Fatalf("Evaluate valid source: %+v %v", r, err)
	}
}

func TestContinuationInputLimitSentinelCompatibility(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	s := &State{
		records: &memoryRecords{},
		root:    "root",
		limits:  Limits{ReadBytes: 1024, WriteBytes: 16, OutputBytes: 1024, DeadlineSeconds: 10},
		cancel:  cancel,
	}
	_, err := s.Perform(ctx, "root", "llm.request", jsontext.Value(`"`+strings.Repeat("a", 32)+`"`), Operation{ModelContinuation: true})
	if err == nil {
		t.Fatal("expected continuation input limit error")
	}
	if !agenttool.IsCorrectable(err) {
		t.Errorf("expected correctable error, got %v", err)
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"direct", err},
		{"wrapped", errors.Wrap(err, "model continuation")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !errors.Is(tc.err, errors.ErrResourceExhausted) {
				t.Errorf("errors.Is(ErrResourceExhausted) = false, got %v", tc.err)
			}
			if !errors.Is(tc.err, ErrContinuationInputLimit) {
				t.Errorf("errors.Is(ErrContinuationInputLimit) = false, got %v", tc.err)
			}
			report := errors.Describe(tc.err)
			if report.Code != "common.resource_exhausted" || report.Kind != errors.ResourceExhausted || report.Message != "Caller resource limit exceeded" || report.Detail != "Continued model request exceeds the script input limit" {
				t.Errorf("unexpected report: %+v", report)
			}
			for _, frame := range errors.Stack(tc.err) {
				if strings.Contains(frame, ".init") {
					t.Errorf("captured init() stack frame: %s", frame)
				}
			}
		})
	}
}

func TestRuntimeOnlyMorningCallReachesTools(t *testing.T) {
	t.Parallel()
	var calls []string
	host := hostFunc(func(ctx context.Context, name string, raw jsontext.Value) (Operation, error) {
		calls = append(calls, name+"@"+CallChannel(ctx))
		return op(true, `{"ok":true}`, nil), nil
	})
	result, _, err := run(t, `export default () => [typeof morning.list_skills, typeof morning.call, morning.call('archive.list', {}, {channel: 'work'}), morning.call('list_skills')]`, host)
	if err != nil || string(result.Output) != `["undefined","function",{"ok":true},{"ok":true}]` || strings.Join(calls, ",") != "archive.list@work,list_skills@" {
		t.Fatalf("result=%s calls=%v err=%v", result.Output, calls, err)
	}
	calls = nil
	for _, code := range []string{`export default () => morning.list_skills({})`, `export default () => morning.call('list_skills', {}, {channel: 'work', other: 1})`} {
		if _, _, err := run(t, code, host); !agenttool.IsCorrectable(err) || len(calls) != 0 {
			t.Fatalf("%s: err=%v calls=%v", code, err, calls)
		}
	}
}
