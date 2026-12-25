package xlog_test

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// ExampleWithError logs once at the boundary that handles the error, using the request ID from context.
func ExampleWithError() {
	var out bytes.Buffer
	base := zerolog.New(&out)
	ctx := base.With().Str(xlog.FieldReqID, "req_example").Logger().WithContext(context.Background())
	err := errors.ErrNotFound.New("The requested resource is absent.")
	xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("resource lookup failed")
	fmt.Print(out.String())
	// Output:
	// {"level":"warn","reqID":"req_example","error":{"code":"common.not_found","kind":"not_found","message":"Resource not found","detail":"The requested resource is absent.","hint":"Verify the resource identifier and scope before requesting it again."},"causeType":"*errors.Error","message":"resource lookup failed"}
}

// ExampleOpen uses JSON stderr output. The application stops its workers before closing the logs;
// main selects the exit code only after run returns and its cleanup has finished.
func ExampleOpen() {
	run := func() (err error) {
		logs, err := xlog.Open(xlog.LogConfig{Level: "info"})
		if err != nil {
			return err
		}
		defer func() { err = stderrors.Join(err, logs.Close()) }()

		worker := logs.Service.With().Str("component", "worker").Logger()
		worker.Info().Msg("worker ready")
		return nil
	}
	fmt.Println(run())
	// Output: <nil>
}

// ExampleFromCtx keeps component fields and the request ID on the same context as the request logger.
func ExampleFromCtx() {
	logs, err := xlog.Open(xlog.LogConfig{})
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := logs.Close(); err != nil {
			panic(err)
		}
	}()
	ctx := logs.WithRequest(context.Background(), "")
	component := zerolog.Ctx(ctx).With().Str("component", "store").Logger()
	ctx = component.WithContext(ctx)
	zerolog.Ctx(ctx).Info().Msg("resource loaded")
	request := xlog.FromCtx(ctx)
	fmt.Println(request.ReqID() == xlog.ReqID(ctx))
	// Output:
	// true
}

// ExampleLoggers_WithRequest shares the request ID across layers. With no Dir both streams use stderr;
// setting Dir instead enables two rotating files.
func ExampleLoggers_WithRequest() {
	logs, err := xlog.Open(xlog.LogConfig{})
	if err != nil {
		panic(err)
	}
	defer func() {
		if err := logs.Close(); err != nil {
			panic(err)
		}
	}()
	ctx := logs.WithRequest(context.Background(), "")
	zerolog.Ctx(ctx).Info().Msg("message processed")
	logs.API(ctx).Info().Str("method", "POST").Str("path", "/messages").Int("status", 200).Msg("request completed")
	fmt.Println(len(xlog.ReqID(ctx)))
	// Output: 30
}
