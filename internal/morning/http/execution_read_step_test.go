package http

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// stepTestRouter mounts only the step detail route and injects the same authorization as the real service.
func stepTestRouter(t *testing.T, executions ExecutionService) *gin.Engine {
	t.Helper()
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
		return &auth.Principal{Kind: auth.LocalAdmin, Subject: "usr_test"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	group := router.Group("", authentication.Middleware())
	group.GET("/stepruns/:stepID", (&Service{executions: executions}).handleStep)
	return router
}

// Message-reading steps in a single-session Run are named read_wave_N and use the same pagination expansion as read_messages, read_messages_N, and read_recent;
// other step outputs are returned unchanged.
func TestStepDetailPagesEveryReadStep(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		execSvc := execution.New(store, wfStore, nil, nil)
		router := stepTestRouter(t, execSvc)

		now := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
		runID := base.NewRunID()
		cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Read Step HTTP"})
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		page1 := workflowdb.NewContent(runID, "json", `[{"id":"m1"},{"id":"m2"}]`)
		page2 := workflowdb.NewContent(runID, "json", `[{"id":"m3"}]`)
		seedStepID := base.NewStepRunID()
		if err := wfStore.CreateStep(ctx, executionmodel.StepRun{
			ID: seedStepID, RunID: runID, Name: "seed_pages", Status: "running",
			InputContentID: page1.ID, CreatedAt: now, StartedAt: now,
		}, &page1); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishStep(ctx, seedStepID, "succeeded", "", &page2); err != nil {
			t.Fatal(err)
		}
		manifestJSON := `{"messages":3,"pages":["` + string(page1.ID) + `","` + string(page2.ID) + `"]}`

		for _, name := range []string{"read_messages", "read_messages_2", "read_wave_1", "read_recent"} {
			t.Run(name, func(t *testing.T) {
				manifest := workflowdb.NewContent(runID, "json", manifestJSON)
				stepID := base.NewStepRunID()
				if err := wfStore.CreateStep(ctx, executionmodel.StepRun{
					ID: stepID, RunID: runID, Name: name, Status: "succeeded",
					OutputContentID: manifest.ID, CreatedAt: now, StartedAt: now, FinishedAt: now,
				}, &manifest); err != nil {
					t.Fatal(err)
				}

				output := stepOutput(t, router, "/stepruns/"+string(stepID))
				if output["messages"] != float64(3) || output["page"] != float64(1) || output["totalPages"] != float64(2) {
					t.Fatalf("first page = %#v", output)
				}
				if items, ok := output["items"].([]any); !ok || len(items) != 2 {
					t.Fatalf("first page items = %#v", output["items"])
				}
				for i, want := range []string{"m1", "m2"} {
					item, ok := output["items"].([]any)[i].(map[string]any)
					if !ok || item["id"] != want {
						t.Fatalf("first page item %d = %#v, want %s", i, item, want)
					}
				}

				output = stepOutput(t, router, "/stepruns/"+string(stepID)+"?outputPage=2")
				if output["page"] != float64(2) {
					t.Fatalf("second page = %#v", output)
				}
				if items, ok := output["items"].([]any); !ok || len(items) != 1 {
					t.Fatalf("second page items = %#v", output["items"])
				}
				item, ok := output["items"].([]any)[0].(map[string]any)
				if !ok || item["id"] != "m3" {
					t.Fatalf("second page item = %#v, want m3", item)
				}

				if code, _ := callRunAPI(t, router, "GET", "/stepruns/"+string(stepID)+"?outputPage=3", ""); code != http.StatusBadRequest {
					t.Fatalf("out-of-range page = %d, want 400", code)
				}
			})
		}

		t.Run("other step", func(t *testing.T) {
			manifest := workflowdb.NewContent(runID, "json", manifestJSON)
			stepID := base.NewStepRunID()
			if err := wfStore.CreateStep(ctx, executionmodel.StepRun{
				ID: stepID, RunID: runID, Name: "estimate_sources", Status: "succeeded",
				OutputContentID: manifest.ID, CreatedAt: now, StartedAt: now, FinishedAt: now,
			}, &manifest); err != nil {
				t.Fatal(err)
			}
			output := stepOutput(t, router, "/stepruns/"+string(stepID))
			if _, paged := output["totalPages"]; paged {
				t.Fatalf("non-read step was paged: %#v", output)
			}
			if output["messages"] != float64(3) || len(output["pages"].([]any)) != 2 {
				t.Fatalf("non-read step output = %#v", output)
			}
		})
	})
}

// stepOutput requests step details and returns the response's output object.
func stepOutput(t *testing.T, router *gin.Engine, path string) map[string]any {
	t.Helper()
	code, envelope := callRunAPI(t, router, "GET", path, "")
	if code != http.StatusOK {
		t.Fatalf("%s = %d: %v", path, code, envelope)
	}
	data, ok := envelope["data"].(map[string]any)
	if !ok {
		t.Fatalf("data = %#v", envelope["data"])
	}
	output, ok := data["output"].(map[string]any)
	if !ok {
		t.Fatalf("output = %#v", data["output"])
	}
	return output
}
