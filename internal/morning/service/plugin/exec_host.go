package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"math"
	"slices"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

func (s *Service) ResolveExec(ctx context.Context, name string, args jsontext.Value) (runtime.Operation, error) {
	scope, _ := ctx.Value(execKey{}).(execScope)
	if scope.name == "" {
		return runtime.Operation{}, agenttool.Deny("Exec requires an installed plugin function")
	}
	if !scope.execAllowed {
		return runtime.Operation{}, agenttool.Deny(`Plugin must declare "exec" in permissions`)
	}
	op := runtime.Operation{ReadOnly: name != "exec.start" && name != "exec.kill" && name != "exec.startService" && name != "exec.stopService"}
	if err := s.catalog.CheckCall(ctx, name, op.ReadOnly); err != nil {
		return op, err
	}
	invalid := agenttool.Correctable(errors.ErrInvalidArgument.New("Invalid " + name + " arguments"))
	switch name {
	case "exec.start":
		var in execStartInput
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true), json.WithUnmarshalers(json.JoinUnmarshalers(json.UnmarshalFromFunc(readExecString), json.UnmarshalFromFunc(readExecBool)))); err != nil || len(in.Argv) == 0 || in.Argv[0] == "" || slices.ContainsFunc(in.Argv, hasNUL) || hasNUL(in.Cwd) {
			return op, invalid
		}
		for key, value := range in.Env {
			if key == "" || strings.Contains(key, "=") || hasNUL(key) || hasNUL(value) {
				return op, invalid
			}
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			id, err := s.startJob(ctx, scope, in)
			if err != nil {
				return nil, err
			}
			return json.Marshal(struct {
				JobID string `json:"jobID"`
			}{id})
		}
	case "exec.wait":
		var in struct {
			JobID   string   `json:"jobID"`
			Seconds *float64 `json:"timeoutSeconds"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil || in.JobID == "" || in.Seconds != nil && *in.Seconds < 0 {
			return op, invalid
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			var timeout <-chan time.Time
			if in.Seconds != nil && *in.Seconds < float64(math.MaxInt64)/float64(time.Second) {
				timer := time.NewTimer(time.Duration(*in.Seconds * float64(time.Second)))
				defer timer.Stop()
				timeout = timer.C
			}
			result, err := s.waitJob(ctx, scope.name, in.JobID, timeout)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		}
	case "exec.kill":
		var in struct {
			JobID string `json:"jobID"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil || in.JobID == "" {
			return op, invalid
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			result, err := s.killJob(ctx, scope.name, in.JobID)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		}
	case "exec.list":
		var in struct{}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
			return op, invalid
		}
		op.Invoke = func(context.Context, *runtime.State, string) (jsontext.Value, error) {
			return json.Marshal(s.listJobs(scope.name, false))
		}
	case "exec.startService":
		var in execStartServiceInput
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true), json.WithUnmarshalers(json.UnmarshalFromFunc(readExecString))); err != nil || !id.ValidSemantic(in.Name) || len(in.Argv) == 0 || in.Argv[0] == "" || slices.ContainsFunc(in.Argv, hasNUL) || hasNUL(in.Cwd) {
			return op, invalid
		}
		for key, value := range in.Env {
			if key == "" || strings.Contains(key, "=") || hasNUL(key) || hasNUL(value) {
				return op, invalid
			}
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			result, err := s.startService(ctx, scope, in)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		}
	case "exec.stopService":
		var in struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true), json.WithUnmarshalers(json.UnmarshalFromFunc(readExecString))); err != nil || !id.ValidSemantic(in.Name) {
			return op, invalid
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			result, err := s.stopService(ctx, scope.name, in.Name)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		}
	case "exec.listServices":
		var in struct{}
		if err := json.Unmarshal(args, &in, json.RejectUnknownMembers(true)); err != nil {
			return op, invalid
		}
		op.Invoke = func(ctx context.Context, _ *runtime.State, _ string) (jsontext.Value, error) {
			result, err := s.listServices(ctx, scope.name)
			if err != nil {
				return nil, err
			}
			return json.Marshal(result)
		}
	default:
		return runtime.Operation{}, errors.ErrNotFound
	}
	return op, nil
}

func readExecString(dec *jsontext.Decoder, value *string) error {
	token, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if token.Kind() != '"' {
		return errors.ErrInvalidArgument
	}
	*value = token.String()
	return nil
}

func readExecBool(dec *jsontext.Decoder, value *bool) error {
	token, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if token.Kind() != 't' && token.Kind() != 'f' {
		return errors.ErrInvalidArgument
	}
	*value = token.Bool()
	return nil
}

func hasNUL(value string) bool { return strings.ContainsRune(value, 0) }
