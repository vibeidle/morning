package workspace

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestWave1bQueryEngineAggregates(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		id, def := f.table("/data/w1b-agg.data", `{
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"Amount","kind":"number"},
				{"name":"Day","kind":"date"},
				{"name":"OccurredAt","kind":"date","config":{"withTime":true}},
				{"name":"Stage","kind":"select","config":{"options":[{"name":"New"},{"name":"Won"},{"name":"Lost"}]}},
				{"name":"Tags","kind":"multiSelect","config":{"options":[{"name":"VIP"},{"name":"Urgent"},{"name":"Renewal"}]}},
				{"name":"Created","kind":"createdAt"}
			]
		}`)

		mustStatus(t, f.batch("", insert(id,
			record{"Title": "Beta", "Amount": 100, "Day": "2026-01-15", "OccurredAt": "2026-01-15T10:00:00Z", "Stage": "Won", "Tags": []string{"VIP", "Urgent"}},
			record{"Title": "Alpha", "Amount": 250, "Day": "2026-02-10", "OccurredAt": "2026-01-31T20:00:00Z", "Stage": "Won", "Tags": []string{"VIP"}},
			record{"Title": "Gamma", "Amount": 100, "Day": "2026-02-20", "OccurredAt": "2026-02-10T08:00:00Z", "Stage": "New", "Tags": []string{"Urgent", "Renewal"}},
			record{"Title": "", "Amount": nil, "Day": nil, "OccurredAt": nil, "Stage": "Lost", "Tags": []string{}},
			record{"Stage": "Lost"},
		)), "")

		overall := f.stats(id, record{
			"aggregate": []record{
				{"name": "total", "op": "count"},
				{"name": "minAmt", "op": "min", "field": "Amount"},
				{"name": "maxAmt", "op": "max", "field": "Amount"},
				{"name": "minDay", "op": "min", "field": "Day"},
				{"name": "maxDay", "op": "max", "field": "Day"},
				{"name": "minTitle", "op": "min", "field": "Title"},
				{"name": "maxTitle", "op": "max", "field": "Title"},
				{"name": "minCreated", "op": "min", "field": "Created"},
				{"name": "maxCreated", "op": "max", "field": "Created"},
				{"name": "distinctAmt", "op": "countDistinct", "field": "Amount"},
				{"name": "emptyTitle", "op": "countEmpty", "field": "Title"},
				{"name": "nonEmptyTitle", "op": "countNonEmpty", "field": "Title"},
				{"name": "pctEmptyTitle", "op": "percentEmpty", "field": "Title"},
				{"name": "pctNonEmptyTitle", "op": "percentNonEmpty", "field": "Title"},
			},
		})
		if len(overall.Items) != 1 {
			t.Fatalf("expected 1 overall item, got %+v", overall)
		}
		row := overall.Items[0]
		if row["total"] != float64(5) {
			t.Fatalf("total = %v, want 5", row["total"])
		}
		if row["minAmt"] != float64(100) || row["maxAmt"] != float64(250) {
			t.Fatalf("min/max Amount = %v/%v, want 100/250", row["minAmt"], row["maxAmt"])
		}
		if row["minDay"] != "2026-01-15" || row["maxDay"] != "2026-02-20" {
			t.Fatalf("min/max Day = %v/%v, want 2026-01-15/2026-02-20", row["minDay"], row["maxDay"])
		}
		if row["minTitle"] != "" || row["maxTitle"] != "Gamma" {
			t.Fatalf("min/max Title = %q/%q, want \"\"/\"Gamma\"", row["minTitle"], row["maxTitle"])
		}
		if row["minCreated"] == nil || row["maxCreated"] == nil {
			t.Fatalf("min/max Created must not be nil: %+v", row)
		}
		if row["distinctAmt"] != float64(2) {
			t.Fatalf("distinctAmt = %v, want 2 (100 and 250)", row["distinctAmt"])
		}
		if row["emptyTitle"] != float64(2) || row["nonEmptyTitle"] != float64(3) {
			t.Fatalf("empty/nonEmpty Title = %v/%v, want 2/3", row["emptyTitle"], row["nonEmptyTitle"])
		}
		if math.Abs(row["pctEmptyTitle"].(float64)-0.4) > 1e-9 || math.Abs(row["pctNonEmptyTitle"].(float64)-0.6) > 1e-9 {
			t.Fatalf("pctEmpty/pctNonEmpty Title = %v/%v, want 0.4/0.6", row["pctEmptyTitle"], row["pctNonEmptyTitle"])
		}

		occFID := string(def.Fields[3].ID)
		byMonthSH := f.stats(id, record{
			"aggregate": []record{{"name": "cnt", "op": "count"}, {"name": "sumAmt", "op": "sum", "field": "Amount"}},
			"groupBy":   []record{{"field": "OccurredAt", "dateTrunc": "month", "timezone": "Asia/Shanghai"}},
			"filter":    record{"field": "OccurredAt", "op": "isNotEmpty"},
			"orderBy":   []record{{"field": "OccurredAt", "source": "group"}},
		})
		if len(byMonthSH.Items) != 2 {
			t.Fatalf("Asia/Shanghai month buckets = %+v, want 2 buckets (2026-01, 2026-02)", byMonthSH.Items)
		}
		g0 := byMonthSH.Items[0]["group"].(map[string]jsontext.Value)
		g1 := byMonthSH.Items[1]["group"].(map[string]jsontext.Value)
		if string(g0[occFID]) != `"2026-01"` || byMonthSH.Items[0]["cnt"] != float64(1) || byMonthSH.Items[0]["sumAmt"] != float64(100) {
			t.Fatalf("Asia/Shanghai bucket 0 = %+v", byMonthSH.Items[0])
		}
		if string(g1[occFID]) != `"2026-02"` || byMonthSH.Items[1]["cnt"] != float64(2) || byMonthSH.Items[1]["sumAmt"] != float64(350) {
			t.Fatalf("Asia/Shanghai bucket 1 = %+v", byMonthSH.Items[1])
		}

		byMonthUTC := f.stats(id, record{
			"aggregate": []record{{"name": "cnt", "op": "count"}},
			"groupBy":   []record{{"field": "OccurredAt", "dateTrunc": "month", "timezone": "UTC"}},
			"filter":    record{"field": "OccurredAt", "op": "isNotEmpty"},
			"orderBy":   []record{{"field": "OccurredAt", "source": "group"}},
		})
		if len(byMonthUTC.Items) != 2 || byMonthUTC.Items[0]["cnt"] != float64(2) || byMonthUTC.Items[1]["cnt"] != float64(1) {
			t.Fatalf("UTC month buckets = %+v, want 2026-01(2), 2026-02(1)", byMonthUTC.Items)
		}

		tagsFID := string(def.Fields[5].ID)
		vipID := string(def.Fields[5].Config.Options[0].ID)
		urgentID := string(def.Fields[5].Config.Options[1].ID)
		byTag := f.stats(id, record{
			"aggregate": []record{
				{"name": "cnt", "op": "count"},
				{"name": "sumAmt", "op": "sum", "field": "Amount"},
			},
			"groupBy": []string{"Tags"},
			"filter":  record{"field": "Tags", "op": "isNotEmpty"},
			"having":  record{"field": "cnt", "op": "gte", "value": 2},
			"orderBy": []record{{"field": "sumAmt", "source": "aggregation", "desc": true}},
			"limit":   1,
		})
		if len(byTag.Items) != 1 || !byTag.Pagination.HasMoreAfter || byTag.Pagination.AfterCursor == "" {
			t.Fatalf("Top-1 tag page = %+v", byTag)
		}
		topGroup := byTag.Items[0]["group"].(map[string]jsontext.Value)
		if string(topGroup[tagsFID]) != `"`+vipID+`"` || byTag.Items[0]["sumAmt"] != float64(350) {
			t.Fatalf("Top-1 tag = %+v, want VIP (%s) with sumAmt=350", byTag.Items[0], vipID)
		}
		byTag2 := f.stats(id, record{
			"aggregate": []record{
				{"name": "cnt", "op": "count"},
				{"name": "sumAmt", "op": "sum", "field": "Amount"},
			},
			"groupBy": []string{"Tags"},
			"filter":  record{"field": "Tags", "op": "isNotEmpty"},
			"having":  record{"field": "cnt", "op": "gte", "value": 2},
			"orderBy": []record{{"field": "sumAmt", "source": "aggregation", "desc": true}},
			"limit":   1,
			"after":   byTag.Pagination.AfterCursor,
		})
		if len(byTag2.Items) != 1 || byTag2.Pagination.HasMoreAfter {
			t.Fatalf("Top-2 tag page = %+v", byTag2)
		}
		secondGroup := byTag2.Items[0]["group"].(map[string]jsontext.Value)
		if string(secondGroup[tagsFID]) != `"`+urgentID+`"` || byTag2.Items[0]["sumAmt"] != float64(200) {
			t.Fatalf("Top-2 tag = %+v, want Urgent (%s) with sumAmt=200", byTag2.Items[0], urgentID)
		}

		// 4. Verify Stats pagination NEVER executes raw WorkspaceRowsExist probe
		var rawExistProbes int
		var sawPGStatementTimeout bool
		hookName := "test:w1b_stats_probe_guard"
		onSQL := func(tx *gorm.DB) {
			sqlText := tx.Statement.SQL.String()
			if strings.HasPrefix(sqlText, "SELECT 1 FROM workspace_rows") {
				rawExistProbes++
			}
			if strings.Contains(sqlText, "SET LOCAL statement_timeout") {
				sawPGStatementTimeout = true
			}
		}
		_ = h.Read().Callback().Query().After("gorm:query").Register(hookName, onSQL)
		_ = h.Read().Callback().Raw().After("gorm:raw").Register(hookName, onSQL)
		t.Cleanup(func() {
			_ = h.Read().Callback().Query().Remove(hookName)
			_ = h.Read().Callback().Raw().Remove(hookName)
		})

		p1 := f.stats(id, record{
			"aggregate": []record{{"name": "cnt", "op": "count"}},
			"groupBy":   []string{"Stage"},
			"limit":     1,
		})
		if len(p1.Items) != 1 || !p1.Pagination.HasMoreAfter {
			t.Fatalf("Stage page 1 = %+v", p1)
		}
		p2 := f.stats(id, record{
			"aggregate": []record{{"name": "cnt", "op": "count"}},
			"groupBy":   []string{"Stage"},
			"limit":     1,
			"after":     p1.Pagination.AfterCursor,
		})
		if len(p2.Items) != 1 {
			t.Fatalf("Stage page 2 = %+v", p2)
		}
		if rawExistProbes != 0 {
			t.Fatalf("Stats executed %d raw WorkspaceRowsExist probes; want 0", rawExistProbes)
		}
		if h.Backend() == database.PostgreSQL && !sawPGStatementTimeout {
			t.Fatalf("expected PostgreSQL QueryGuard to issue SET LOCAL statement_timeout")
		}

		shortCtx, cancel := context.WithDeadline(f.ctx, time.Now().Add(-time.Second))
		defer cancel()
		if _, err := f.s.Stats(shortCtx, wire(t, id), wire(t, record{"aggregate": []record{{"name": "n", "op": "count"}}})); !stderrors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expired context expected DeadlineExceeded, got %v", err)
		}
	})
}

func TestWave1bCrossTableJoinsAndChannelGuard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)
		ch1 := base.NewChannelID()
		ch2 := base.NewChannelID()
		for _, ch := range []base.ChannelID{ch1, ch2} {
			if err := h.Write().Create(&model.Channel{ID: ch, Name: string(ch), ChannelType: "discord", AccountID: string(ch)}).Error; err != nil {
				t.Fatal(err)
			}
		}
		owner1 := "morning://channels/" + string(ch1) + "/contacts/u1"
		owner2 := "morning://channels/" + string(ch2) + "/contacts/u2"

		custID, custDef := f.table("/data/w1b-customers.data", `{
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Industry","kind":"select","config":{"options":[{"name":"SaaS"},{"name":"FinTech"}]}},
				{"name":"Region","kind":"text"},
				{"name":"Owner","kind":"identity"}
			]
		}`)
		ordID, _ := f.table("/data/w1b-orders.data", `{
			"fields":[
				{"name":"Code","kind":"text","primary":true},
				{"name":"Customer","kind":"relation","config":{"table":"`+string(custID)+`"}},
				{"name":"Amount","kind":"number"},
				{"name":"OrderDate","kind":"date"}
			]
		}`)

		custRes := f.batch("", insert(custID,
			record{"Name": "Acme", "Industry": "SaaS", "Region": "East", "Owner": owner1},
			record{"Name": "Globex", "Industry": "SaaS", "Region": "West", "Owner": owner2},
			record{"Name": "BankCo", "Industry": "FinTech", "Region": "East", "Owner": owner2},
		))
		mustStatus(t, custRes, "")
		acmeID, globexID, bankID := custRes.Items[0].RowID, custRes.Items[1].RowID, custRes.Items[2].RowID

		mustStatus(t, f.batch("", insert(ordID,
			record{"Code": "O1", "Customer": acmeID, "Amount": 300, "OrderDate": "2026-01-10"},
			record{"Code": "O2", "Customer": acmeID, "Amount": 200, "OrderDate": "2026-01-15"},
			record{"Code": "O3", "Customer": globexID, "Amount": 800, "OrderDate": "2026-02-01"},
			record{"Code": "O4", "Customer": bankID, "Amount": 999, "OrderDate": "2026-02-05"},
		)), "")

		regionFID := string(custDef.Fields[2].ID)
		fwd := f.stats(ordID, record{
			"joins": []record{
				{"alias": "cust", "viaField": "Customer", "direction": "forward", "type": "inner"},
			},
			"filter":    record{"field": "cust.Industry", "op": "is", "value": "SaaS"},
			"groupBy":   []string{"cust.Region"},
			"aggregate": []record{{"name": "rev", "op": "sum", "field": "Amount"}, {"name": "orders", "op": "count"}},
			"orderBy":   []record{{"field": "rev", "source": "aggregation", "desc": true}},
		})
		if len(fwd.Items) != 2 {
			t.Fatalf("forward join stats = %+v, want 2 regions (West=800, East=500)", fwd.Items)
		}
		g0 := fwd.Items[0]["group"].(map[string]jsontext.Value)
		g1 := fwd.Items[1]["group"].(map[string]jsontext.Value)
		if string(g0["cust."+regionFID]) != `"West"` || fwd.Items[0]["rev"] != float64(800) {
			t.Fatalf("forward top-1 = %+v, want West/800", fwd.Items[0])
		}
		if string(g1["cust."+regionFID]) != `"East"` || fwd.Items[1]["rev"] != float64(500) || fwd.Items[1]["orders"] != float64(2) {
			t.Fatalf("forward top-2 = %+v, want East/500/2", fwd.Items[1])
		}

		nameFID := string(custDef.Fields[0].ID)
		back := f.stats(custID, record{
			"joins": []record{
				{"alias": "ord", "viaField": "Customer", "direction": "backlink", "fromTable": string(ordID), "type": "inner"},
			},
			"filter":    record{"field": "ord.Amount", "op": "gte", "value": 250},
			"groupBy":   []string{"Name"},
			"aggregate": []record{{"name": "orderCnt", "op": "count"}, {"name": "totalAmt", "op": "sum", "field": "ord.Amount"}},
			"orderBy":   []record{{"field": "totalAmt", "source": "aggregation", "desc": true}},
		})
		if len(back.Items) != 3 {
			t.Fatalf("backlink join stats = %+v, want 3 customers (BankCo=999, Globex=800, Acme=300)", back.Items)
		}
		bg0 := back.Items[0]["group"].(map[string]jsontext.Value)
		bg2 := back.Items[2]["group"].(map[string]jsontext.Value)
		if string(bg0[nameFID]) != `"BankCo"` || back.Items[0]["totalAmt"] != float64(999) {
			t.Fatalf("backlink top-1 = %+v", back.Items[0])
		}
		if string(bg2[nameFID]) != `"Acme"` || back.Items[2]["totalAmt"] != float64(300) || back.Items[2]["orderCnt"] != float64(1) {
			t.Fatalf("backlink top-3 = %+v", back.Items[2])
		}

		joinedRows := f.page(ordID, record{
			"joins":  []record{{"alias": "cust", "viaField": "Customer", "direction": "forward", "type": "inner"}},
			"filter": record{"field": "cust.Region", "op": "eq", "value": "East"},
		})
		if len(joinedRows.Items) != 3 {
			t.Fatalf("joined rows East = %d, want 3 (O1, O2, O4)", len(joinedRows.Items))
		}

		partialPrincipal := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
			ID:                 "key_partial_w1b",
			WorkspaceRead:      true,
			ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch1), ReadOnly: true}},
		})
		partialCtx := auth.WithPrincipal(t.Context(), partialPrincipal)

		_, err := f.s.Rows(partialCtx, wire(t, ordID), wire(t, record{
			"joins":  []record{{"alias": "cust", "viaField": "Customer"}},
			"filter": record{"field": "cust.Owner", "op": "eq", "value": owner2},
		}))
		if !stderrors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("partial principal filter on joined channel field: got %v, want ErrPermissionDenied", err)
		}
		_, err = f.s.Rows(partialCtx, wire(t, ordID), wire(t, record{
			"joins": []record{{"alias": "cust", "viaField": "Customer"}},
			"sort":  []record{{"field": "cust.Owner"}},
		}))
		if !stderrors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("partial principal sort on joined channel field: got %v, want ErrPermissionDenied", err)
		}
		_, err = f.s.Stats(partialCtx, wire(t, ordID), wire(t, record{
			"joins":     []record{{"alias": "cust", "viaField": "Customer"}},
			"groupBy":   []string{"cust.Owner"},
			"aggregate": []record{{"name": "n", "op": "count"}},
		}))
		if !stderrors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("partial principal groupBy on joined channel field: got %v, want ErrPermissionDenied", err)
		}
		_, err = f.s.Stats(partialCtx, wire(t, ordID), wire(t, record{
			"joins":     []record{{"alias": "cust", "viaField": "Customer"}},
			"filter":    record{"field": "cust.Owner", "op": "isNotEmpty"},
			"aggregate": []record{{"name": "n", "op": "count"}},
		}))
		if !stderrors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("partial principal stats filter on joined channel field: got %v, want ErrPermissionDenied", err)
		}

		_, err = f.s.Stats(f.ctx, wire(t, ordID), wire(t, record{
			"joins":     []record{{"alias": "bad", "viaField": "Code"}},
			"aggregate": []record{{"name": "n", "op": "count"}},
		}))
		if b := business(err); b == nil || b.Code != "invalid_field" {
			t.Fatalf("non-relation viaField: got %v, want invalid_field", err)
		}

		_, err = f.s.Stats(f.ctx, wire(t, ordID), wire(t, record{
			"joins": []record{
				{"alias": "c1", "viaField": "Customer"},
				{"alias": "c2", "viaField": "Customer"},
				{"alias": "c3", "viaField": "Customer"},
				{"alias": "c4", "viaField": "Customer"},
			},
			"aggregate": []record{{"name": "n", "op": "count"}},
		}))
		if b := business(err); b == nil || b.Code != "invalid_field" {
			t.Fatalf(">3 joins: got %v, want invalid_field", err)
		}

		if _, err := json.Marshal(fwd); err != nil {
			t.Fatal(err)
		}
	})
}

func TestWave1bMultiValueJoinFanoutPrevention(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		targetID, targetDef := f.table("/data/w1b-mv-targets.data", `{
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Category","kind":"select","config":{"options":[{"name":"SaaS"},{"name":"FinTech"}]}},
				{"name":"Rank","kind":"number"}
			]
		}`)
		saasID := string(targetDef.Fields[1].Config.Options[0].ID)
		fintechID := string(targetDef.Fields[1].Config.Options[1].ID)

		srcID, _ := f.table("/data/w1b-mv-sources.data", `{
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"Amount","kind":"number"},
				{"name":"Targets","kind":"relation","config":{"table":"`+string(targetID)+`","multiple":true}}
			]
		}`)

		tRes := f.batch("", insert(targetID,
			record{"Name": "T1", "Category": saasID, "Rank": 10},
			record{"Name": "T2", "Category": saasID, "Rank": 20},
			record{"Name": "T3", "Category": fintechID, "Rank": 5},
		))
		t1 := string(tRes.Items[0].RowID)
		t2 := string(tRes.Items[1].RowID)
		t3 := string(tRes.Items[2].RowID)

		sRes := f.batch("", insert(srcID,
			record{"Title": "S1", "Amount": 10, "Targets": []string{t1, t2}},
			record{"Title": "S2", "Amount": 30, "Targets": []string{t1, t3}},
		))
		s1 := sRes.Items[0].RowID
		s2 := sRes.Items[1].RowID

		s1Stats := f.stats(srcID, record{
			"joins":     []record{{"alias": "t", "viaField": "Targets"}},
			"filter":    record{"field": "Title", "op": "eq", "value": "S1"},
			"aggregate": []record{{"name": "cnt", "op": "count"}, {"name": "sumAmt", "op": "sum", "field": "Amount"}},
		})
		if len(s1Stats.Items) != 1 || s1Stats.Items[0]["cnt"] != float64(1) || s1Stats.Items[0]["sumAmt"] != float64(10) {
			t.Fatalf("Scenario A S1 ungrouped stats with 2 targets = %+v, want cnt=1 sumAmt=10", s1Stats.Items)
		}

		saasFilterStats := f.stats(srcID, record{
			"joins":     []record{{"alias": "t", "viaField": "Targets"}},
			"filter":    record{"field": "t.Category", "op": "eq", "value": saasID},
			"aggregate": []record{{"name": "cnt", "op": "count"}, {"name": "sumAmt", "op": "sum", "field": "Amount"}},
		})
		if len(saasFilterStats.Items) != 1 || saasFilterStats.Items[0]["cnt"] != float64(2) || saasFilterStats.Items[0]["sumAmt"] != float64(40) {
			t.Fatalf("Scenario A SaaS-filtered stats = %+v, want cnt=2 sumAmt=40", saasFilterStats.Items)
		}

		catKey := "t." + string(targetDef.Fields[1].ID)
		byCat := f.stats(srcID, record{
			"joins":     []record{{"alias": "t", "viaField": "Targets"}},
			"groupBy":   []string{"t.Category"},
			"aggregate": []record{{"name": "cnt", "op": "count"}, {"name": "sumAmt", "op": "sum", "field": "Amount"}},
			"orderBy":   []record{{"field": "sumAmt", "source": "aggregation", "desc": true}},
		})
		if len(byCat.Items) != 2 {
			t.Fatalf("Scenario B grouped stats = %+v, want 2 category groups", byCat.Items)
		}
		g0 := byCat.Items[0]["group"].(map[string]jsontext.Value)
		g1 := byCat.Items[1]["group"].(map[string]jsontext.Value)
		if string(g0[catKey]) != `"`+saasID+`"` || byCat.Items[0]["cnt"] != float64(2) || byCat.Items[0]["sumAmt"] != float64(40) {
			t.Fatalf("Scenario B SaaS group = %+v, want cnt=2 sumAmt=40", byCat.Items[0])
		}
		if string(g1[catKey]) != `"`+fintechID+`"` || byCat.Items[1]["cnt"] != float64(1) || byCat.Items[1]["sumAmt"] != float64(30) {
			t.Fatalf("Scenario B FinTech group = %+v, want cnt=1 sumAmt=30", byCat.Items[1])
		}

		rowsSingle, err := f.s.Rows(f.ctx, wire(t, srcID), wire(t, record{
			"joins":        []record{{"alias": "t", "viaField": "Targets"}},
			"filter":       record{"field": "Title", "op": "eq", "value": "S1"},
			"sort":         []record{{"field": "t.Rank"}},
			"includeCount": true,
		}))
		if err != nil {
			t.Fatal(err)
		}
		if rowsSingle.Total == nil || *rowsSingle.Total != 1 || len(rowsSingle.Items) != 1 || rowsSingle.Items[0].RowID != s1 {
			t.Fatalf("Rows joined sort single source row = total:%v items:%d, want total=1 len=1", rowsSingle.Total, len(rowsSingle.Items))
		}

		rowsAll, err := f.s.Rows(f.ctx, wire(t, srcID), wire(t, record{
			"joins":        []record{{"alias": "t", "viaField": "Targets"}},
			"sort":         []record{{"field": "t.Rank"}},
			"includeCount": true,
		}))
		if err != nil {
			t.Fatal(err)
		}
		if rowsAll.Total == nil || *rowsAll.Total != 2 || len(rowsAll.Items) != 2 {
			t.Fatalf("Rows joined sort all = total:%v items:%d, want total=2 len=2", rowsAll.Total, len(rowsAll.Items))
		}
		if rowsAll.Items[0].RowID != s2 || rowsAll.Items[1].RowID != s1 {
			t.Fatalf("Rows joined sort order = [%s, %s], want [%s (min Rank 5), %s (min Rank 10)]", rowsAll.Items[0].RowID, rowsAll.Items[1].RowID, s2, s1)
		}

		win1, err := f.s.Window(f.ctx, wire(t, srcID), wire(t, record{
			"joins":        []record{{"alias": "t", "viaField": "Targets"}},
			"sort":         []record{{"field": "t.Rank"}},
			"offset":       0,
			"limit":        1,
			"includeCount": true,
		}))
		if err != nil {
			t.Fatal(err)
		}
		if win1.Total == nil || *win1.Total != 2 || len(win1.Items) != 1 || win1.Items[0].RowID != s2 || !win1.HasMore || win1.NextOffset == nil || *win1.NextOffset != 1 {
			t.Fatalf("Window joined sort page 1 = %+v", win1)
		}
		win2, err := f.s.Window(f.ctx, wire(t, srcID), wire(t, record{
			"joins":        []record{{"alias": "t", "viaField": "Targets"}},
			"sort":         []record{{"field": "t.Rank"}},
			"offset":       *win1.NextOffset,
			"limit":        1,
			"includeCount": true,
		}))
		if err != nil {
			t.Fatal(err)
		}
		if len(win2.Items) != 1 || win2.Items[0].RowID != s1 || win2.HasMore {
			t.Fatalf("Window joined sort page 2 = %+v, want [S1] hasMore=false", win2)
		}

		ordID, _ := f.table("/data/w1b-mv-orders.data", `{
			"fields":[
				{"name":"Code","kind":"text","primary":true},
				{"name":"Source","kind":"relation","config":{"table":"`+string(srcID)+`"}},
				{"name":"Price","kind":"number"}
			]
		}`)
		f.batch("", insert(ordID,
			record{"Code": "O1", "Source": string(s1), "Price": 100},
			record{"Code": "O2", "Source": string(s1), "Price": 200},
		))
		scStats := f.stats(srcID, record{
			"joins": []record{
				{"alias": "ord", "viaField": "Source", "direction": "backlink", "fromTable": string(ordID)},
				{"alias": "t", "viaField": "Targets"},
			},
			"filter": record{"field": "t.Category", "op": "eq", "value": saasID},
			"aggregate": []record{
				{"name": "orderCnt", "op": "count", "field": "ord.Code"},
				{"name": "totalPrice", "op": "sum", "field": "ord.Price"},
			},
		})
		if len(scStats.Items) != 1 || scStats.Items[0]["orderCnt"] != float64(2) || scStats.Items[0]["totalPrice"] != float64(300) {
			t.Fatalf("Scenario C backlink measure + unreferenced 1-to-N join = %+v, want orderCnt=2 totalPrice=300", scStats.Items)
		}
	})
}

func TestWave1bDateTruncDSTWideRangeAndTransitions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		wideID, wideDef := f.table("/data/w1b-dst-wide.data", `{
			"fields":[
				{"name":"Label","kind":"text","primary":true},
				{"name":"At","kind":"date","config":{"withTime":true}}
			]
		}`)
		atFID := string(wideDef.Fields[1].ID)
		f.batch("", insert(wideID,
			record{"Label": "Ancient", "At": "0001-01-01T00:00:00Z"},
			record{"Label": "FarFuture", "At": "9999-01-01T00:00:00Z"},
		))
		wideStats := f.stats(wideID, record{
			"aggregate": []record{{"name": "cnt", "op": "count"}},
			"groupBy":   []record{{"field": "At", "dateTrunc": "year", "timezone": "America/New_York"}},
			"orderBy":   []record{{"field": "At", "source": "group"}},
		})
		if len(wideStats.Items) != 2 {
			t.Fatalf("wide DST range 0001..9999 = %+v, want 2 groups", wideStats.Items)
		}
		lastG := wideStats.Items[1]["group"].(map[string]jsontext.Value)
		if string(lastG[atFID]) != `"9998"` || wideStats.Items[0]["cnt"] != float64(1) || wideStats.Items[1]["cnt"] != float64(1) {
			t.Fatalf("wide DST range buckets = %+v, want 2 buckets ending with \"9998\"", wideStats.Items)
		}

		manyID, _ := f.table("/data/w1b-dst-many.data", `{
			"fields":[
				{"name":"Label","kind":"text","primary":true},
				{"name":"At","kind":"date","config":{"withTime":true}}
			]
		}`)
		manyRows := make([]record, 0, 270)
		for yr := 1950; yr < 2220; yr++ {
			manyRows = append(manyRows, record{
				"Label": fmt.Sprintf("Y%d", yr),
				"At":    fmt.Sprintf("%04d-01-01T00:00:00Z", yr),
			})
		}
		f.batch("", insert(manyID, manyRows...))
		manyStats := f.stats(manyID, record{
			"aggregate": []record{{"name": "cnt", "op": "count"}},
			"groupBy":   []record{{"field": "At", "dateTrunc": "year", "timezone": "America/New_York"}},
			"limit":     500,
		})
		if len(manyStats.Items) != 270 {
			t.Fatalf(">256 distinct years DST stats = %d groups, want 270", len(manyStats.Items))
		}

		dstID, dstDef := f.table("/data/w1b-dst-nyc.data", `{
			"fields":[
				{"name":"Label","kind":"text","primary":true},
				{"name":"At","kind":"date","config":{"withTime":true}}
			]
		}`)
		dstFID := string(dstDef.Fields[1].ID)
		f.batch("", insert(dstID,
			record{"Label": "2024-spring-pre", "At": "2024-03-10T04:59:59Z"},
			record{"Label": "2024-spring-day", "At": "2024-03-10T05:00:00Z"},
			record{"Label": "2024-spring-post-late", "At": "2024-03-11T03:59:59Z"},
			record{"Label": "2024-spring-next", "At": "2024-03-11T04:00:00Z"},
			record{"Label": "2024-fall-pre", "At": "2024-11-03T03:59:59Z"},
			record{"Label": "2024-fall-day", "At": "2024-11-04T04:59:59Z"},
			record{"Label": "2024-fall-next", "At": "2024-11-04T05:00:00Z"},
			record{"Label": "2025-spring-post", "At": "2025-03-10T03:59:59Z"},
			record{"Label": "2025-fall-day", "At": "2025-11-03T04:59:59Z"},
			record{"Label": "2026-spring-post", "At": "2026-03-09T03:59:59Z"},
			record{"Label": "2026-fall-day", "At": "2026-11-02T04:59:59Z"},
		))
		dstStats := f.stats(dstID, record{
			"aggregate": []record{{"name": "cnt", "op": "count"}},
			"groupBy":   []record{{"field": "At", "dateTrunc": "day", "timezone": "America/New_York"}},
			"orderBy":   []record{{"field": "At", "source": "group"}},
		})
		got := map[string]float64{}
		for _, item := range dstStats.Items {
			g := item["group"].(map[string]jsontext.Value)
			var day string
			if err := json.Unmarshal(g[dstFID], &day); err != nil {
				t.Fatal(err)
			}
			got[day] = item["cnt"].(float64)
		}
		want := map[string]float64{
			"2024-03-09": 1,
			"2024-03-10": 2,
			"2024-03-11": 1,
			"2024-11-02": 1,
			"2024-11-03": 1,
			"2024-11-04": 1,
			"2025-03-09": 1,
			"2025-11-02": 1,
			"2026-03-08": 1,
			"2026-11-01": 1,
		}
		if len(got) != len(want) {
			t.Fatalf("NYC 2024-2026 DST day buckets = %+v, want %+v", got, want)
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("NYC DST bucket %s = %v, want %v (all=%+v)", k, got[k], v, got)
			}
		}

		dstProbeID, dstProbeDef := f.table("/data/w1b-dst-probe.data", `{
			"fields":[
				{"name":"Label","kind":"text","primary":true},
				{"name":"At","kind":"date","config":{"withTime":true}}
			]
		}`)
		dstProbeFID := string(dstProbeDef.Fields[1].ID)
		dstProbeRows := make([]record, 0, 272)
		for yr := 1800; yr <= 2069; yr++ {
			dstProbeRows = append(dstProbeRows, record{
				"Label": fmt.Sprintf("A%d", yr),
				"At":    fmt.Sprintf("%04d-01-01T00:00:00Z", yr),
			})
		}
		dstProbeRows = append(dstProbeRows,
			record{"Label": "Spring2024", "At": "2024-03-11T04:30:00Z"},
			record{"Label": "Summer2070", "At": "2070-07-01T04:30:00Z"},
		)
		f.batch("", insert(dstProbeID, dstProbeRows...))
		dstProbeStats := f.stats(dstProbeID, record{
			"aggregate": []record{{"name": "cnt", "op": "count"}},
			"groupBy":   []record{{"field": "At", "dateTrunc": "day", "timezone": "America/New_York"}},
			"limit":     500,
		})
		dstProbeBuckets := map[string]float64{}
		for _, item := range dstProbeStats.Items {
			g := item["group"].(map[string]jsontext.Value)
			var day string
			if err := json.Unmarshal(g[dstProbeFID], &day); err != nil {
				t.Fatal(err)
			}
			dstProbeBuckets[day] = item["cnt"].(float64)
		}
		if dstProbeBuckets["2024-03-11"] != 1 || dstProbeBuckets["2070-07-01"] != 1 {
			t.Fatalf("DST probe missing expected EDT days: 2024-03-11=%v, 2070-07-01=%v, 2070-06-30=%v",
				dstProbeBuckets["2024-03-11"], dstProbeBuckets["2070-07-01"], dstProbeBuckets["2070-06-30"])
		}

		treeID, treeDef := f.table("/data/w1b-dst-tree-300y.data", `{
			"fields":[
				{"name":"Label","kind":"text","primary":true},
				{"name":"At","kind":"date","config":{"withTime":true}}
			]
		}`)
		treeFID := string(treeDef.Fields[1].ID)
		treeRows := make([]record, 0, 600)
		for yr := 1920; yr < 2220; yr++ {
			treeRows = append(treeRows,
				record{"Label": fmt.Sprintf("W%d", yr), "At": fmt.Sprintf("%04d-01-15T04:30:00Z", yr)},
				record{"Label": fmt.Sprintf("S%d", yr), "At": fmt.Sprintf("%04d-07-01T04:30:00Z", yr)},
			)
		}
		f.batch("", insert(treeID, treeRows[:300]...))
		f.batch("", insert(treeID, treeRows[300:]...))
		treeBuckets := map[string]float64{}
		for offset := 0; offset < 600; offset += 500 {
			page := f.stats(treeID, record{
				"aggregate": []record{{"name": "cnt", "op": "count"}},
				"groupBy":   []record{{"field": "At", "dateTrunc": "day", "timezone": "America/New_York"}},
				"orderBy":   []record{{"field": "At", "source": "group"}},
				"offset":    offset,
				"limit":     500,
			})
			for _, item := range page.Items {
				g := item["group"].(map[string]jsontext.Value)
				var day string
				if err := json.Unmarshal(g[treeFID], &day); err != nil {
					t.Fatal(err)
				}
				treeBuckets[day] = item["cnt"].(float64)
			}
		}
		if len(treeBuckets) != 600 {
			t.Fatalf("300-year binary-tree DST buckets count = %d, want 600", len(treeBuckets))
		}
		for _, expectedDay := range []string{
			"1920-01-14", "1920-07-01",
			"2024-01-14", "2024-07-01",
			"2070-01-14", "2070-07-01",
			"2219-01-14", "2219-07-01",
		} {
			if treeBuckets[expectedDay] != 1 {
				t.Fatalf("300-year binary-tree DST bucket %s = %v, want 1", expectedDay, treeBuckets[expectedDay])
			}
		}
	})
}

func TestWave1bMixedGrainJoinAggregates(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		targetID, _ := f.table("/data/w1b-mg-targets.data", `{
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Rank","kind":"number"}
			]
		}`)
		tRes := f.batch("", insert(targetID,
			record{"Name": "T1", "Rank": 10},
			record{"Name": "T2", "Rank": 20},
		))
		t1, t2 := string(tRes.Items[0].RowID), string(tRes.Items[1].RowID)

		srcID, srcDef := f.table("/data/w1b-mg-sources.data", `{
			"fields":[
				{"name":"Title","kind":"text","primary":true},
				{"name":"Amount","kind":"number"},
				{"name":"Tags","kind":"multiSelect","config":{"options":[{"name":"a"},{"name":"b"}]}},
				{"name":"Targets","kind":"relation","config":{"table":"`+string(targetID)+`","multiple":true}}
			]
		}`)
		tagA := string(srcDef.Fields[2].Config.Options[0].ID)
		tagB := string(srcDef.Fields[2].Config.Options[1].ID)
		tagsFID := string(srcDef.Fields[2].ID)

		sRes := f.batch("", insert(srcID,
			record{"Title": "S1", "Amount": 10, "Tags": []string{tagA, tagB}, "Targets": []string{t1, t2}},
			record{"Title": "S2", "Amount": 30, "Tags": []string{tagA}},
		))
		s1 := string(sRes.Items[0].RowID)

		ordID, _ := f.table("/data/w1b-mg-orders.data", `{
			"fields":[
				{"name":"Code","kind":"text","primary":true},
				{"name":"Source","kind":"relation","config":{"table":"`+string(srcID)+`"}},
				{"name":"Price","kind":"number"}
			]
		}`)
		f.batch("", insert(ordID,
			record{"Code": "O1", "Source": s1, "Price": 100},
			record{"Code": "O2", "Source": s1, "Price": 200},
		))

		a0 := f.stats(srcID, record{
			"joins": []record{
				{"alias": "ord", "viaField": "Source", "direction": "backlink", "fromTable": string(ordID)},
			},
			"aggregate": []record{
				{"name": "n", "op": "count"},
				{"name": "sumAmt", "op": "sum", "field": "Amount"},
			},
		})
		if len(a0.Items) != 1 || a0.Items[0]["n"] != float64(2) || a0.Items[0]["sumAmt"] != float64(40) {
			t.Fatalf("A0 = %+v, want n=2 sumAmt=40", a0.Items)
		}

		a1 := f.stats(srcID, record{
			"joins": []record{
				{"alias": "ord", "viaField": "Source", "direction": "backlink", "fromTable": string(ordID)},
			},
			"aggregate": []record{
				{"name": "n", "op": "count"},
				{"name": "sumAmt", "op": "sum", "field": "Amount"},
				{"name": "sumPrice", "op": "sum", "field": "ord.Price"},
				{"name": "ordCnt", "op": "count", "field": "ord.Code"},
			},
		})
		if len(a1.Items) != 1 || a1.Items[0]["n"] != float64(2) || a1.Items[0]["sumAmt"] != float64(40) || a1.Items[0]["sumPrice"] != float64(300) || a1.Items[0]["ordCnt"] != float64(2) {
			t.Fatalf("A1 = %+v, want n=2 sumAmt=40 sumPrice=300 ordCnt=2", a1.Items)
		}

		b1 := f.stats(srcID, record{
			"joins": []record{
				{"alias": "ord", "viaField": "Source", "direction": "backlink", "fromTable": string(ordID)},
				{"alias": "t", "viaField": "Targets"},
			},
			"filter": record{"field": "Title", "op": "eq", "value": "S1"},
			"aggregate": []record{
				{"name": "n", "op": "count"},
				{"name": "sumAmt", "op": "sum", "field": "Amount"},
				{"name": "sumPrice", "op": "sum", "field": "ord.Price"},
				{"name": "sumRank", "op": "sum", "field": "t.Rank"},
			},
		})
		if len(b1.Items) != 1 || b1.Items[0]["n"] != float64(1) || b1.Items[0]["sumAmt"] != float64(10) || b1.Items[0]["sumPrice"] != float64(300) || b1.Items[0]["sumRank"] != float64(30) {
			t.Fatalf("B1 = %+v, want n=1 sumAmt=10 sumPrice=300 sumRank=30", b1.Items)
		}

		i1 := f.stats(srcID, record{
			"joins": []record{
				{"alias": "ord", "viaField": "Source", "direction": "backlink", "fromTable": string(ordID)},
			},
			"groupBy": []string{"Tags"},
			"aggregate": []record{
				{"name": "sa", "op": "sum", "field": "Amount"},
				{"name": "sp", "op": "sum", "field": "ord.Price"},
			},
			"orderBy": []record{{"field": "sa", "source": "aggregation", "desc": true}},
		})
		if len(i1.Items) != 2 {
			t.Fatalf("I1 = %+v, want 2 tag groups", i1.Items)
		}
		ig0 := i1.Items[0]["group"].(map[string]jsontext.Value)
		ig1 := i1.Items[1]["group"].(map[string]jsontext.Value)
		if string(ig0[tagsFID]) != `"`+tagA+`"` || i1.Items[0]["sa"] != float64(40) || i1.Items[0]["sp"] != float64(300) {
			t.Fatalf("I1 tag a = %+v, want sa=40 sp=300", i1.Items[0])
		}
		if string(ig1[tagsFID]) != `"`+tagB+`"` || i1.Items[1]["sa"] != float64(10) || i1.Items[1]["sp"] != float64(300) {
			t.Fatalf("I1 tag b = %+v, want sa=10 sp=300", i1.Items[1])
		}
	})
}

func TestWave1bSQLiteJoinQueryPlanAndScale(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		custID, custDef := f.table("/data/w1b-plan-cust.data", `{
			"fields":[
				{"name":"Name","kind":"text","primary":true},
				{"name":"Region","kind":"text"}
			]
		}`)
		ordID, ordDef := f.table("/data/w1b-plan-ord.data", `{
			"fields":[
				{"name":"Code","kind":"text","primary":true},
				{"name":"Customer","kind":"relation","config":{"table":"`+string(custID)+`"}},
				{"name":"Amount","kind":"number"}
			]
		}`)

		custRows := make([]record, 200)
		regions := []string{"North", "South", "East", "West"}
		for i := range 200 {
			custRows[i] = record{"Name": fmt.Sprintf("C%03d", i), "Region": regions[i%len(regions)]}
		}
		custRes := f.batch("", insert(custID, custRows...))
		custIDs := make([]string, 200)
		for i, item := range custRes.Items {
			custIDs[i] = string(item.RowID)
		}

		for chunk := range 10 {
			ordRows := make([]record, 500)
			for i := range 500 {
				idx := chunk*500 + i
				ordRows[i] = record{
					"Code":     fmt.Sprintf("O%05d", idx),
					"Customer": custIDs[idx%200],
					"Amount":   float64(1 + idx%10),
				}
			}
			f.batch("", insert(ordID, ordRows...))
		}

		if h.Backend() == database.SQLite {
			ordSnap := mustSnapshot(t, ordID, ordDef)
			custSnap := mustSnapshot(t, custID, custDef)
			viaField, err := ordSnap.Field("Customer", "")
			if err != nil {
				t.Fatal(err)
			}
			type planRow struct {
				Detail string `gorm:"column:detail"`
			}
			for _, jt := range []string{"LEFT", "INNER"} {
				fwdScope := &queryScope{
					main: &writeTable{Snapshot: ordSnap},
					joins: []queryJoin{{
						alias:       "cust",
						sqlAlias:    "j0",
						relAlias:    "jr0",
						table:       &writeTable{Snapshot: custSnap},
						viaField:    viaField,
						direction:   "forward",
						joinType:    jt,
						parentAlias: "r",
						parentTable: &writeTable{Snapshot: ordSnap},
					}},
				}
				var fwdRows []planRow
				if err := h.Read().Raw("EXPLAIN QUERY PLAN SELECT COUNT(*) FROM workspace_rows AS r " + fwdScope.joinSQL() + " WHERE r.table_id = '" + string(ordID) + "'").Scan(&fwdRows).Error; err != nil {
					t.Fatal(err)
				}
				fwdPlan := make([]string, len(fwdRows))
				for i, pr := range fwdRows {
					fwdPlan[i] = pr.Detail
				}
				fwdJoined := strings.Join(fwdPlan, "\n")
				if strings.Contains(fwdJoined, "idx_workspace_relation_field") || strings.Contains(fwdJoined, "idx_workspace_relation_target") || !strings.Contains(fwdJoined, "source_id=?") {
					t.Fatalf("SQLite forward %s join plan must use PK source_id=? and never idx_workspace_relation_field/target:\n%s", jt, fwdJoined)
				}

				backScope := &queryScope{
					main: &writeTable{Snapshot: custSnap},
					joins: []queryJoin{{
						alias:       "ord",
						sqlAlias:    "j0",
						relAlias:    "jr0",
						table:       &writeTable{Snapshot: ordSnap},
						viaField:    viaField,
						direction:   "backlink",
						joinType:    jt,
						parentAlias: "r",
						parentTable: &writeTable{Snapshot: custSnap},
					}},
				}
				var backRows []planRow
				if err := h.Read().Raw("EXPLAIN QUERY PLAN SELECT COUNT(*) FROM workspace_rows AS r " + backScope.joinSQL() + " WHERE r.table_id = '" + string(custID) + "'").Scan(&backRows).Error; err != nil {
					t.Fatal(err)
				}
				backPlan := make([]string, len(backRows))
				for i, pr := range backRows {
					backPlan[i] = pr.Detail
				}
				backJoined := strings.Join(backPlan, "\n")
				wantTarget := "idx_workspace_relation_target"
				if jt == "LEFT" {
					wantTarget = "idx_workspace_relation_target (node_id=? AND row_id=?)"
				}
				if strings.Contains(backJoined, "idx_workspace_relation_field") || !strings.Contains(backJoined, wantTarget) {
					t.Fatalf("SQLite backlink %s join plan must use %s and never idx_workspace_relation_field:\n%s", jt, wantTarget, backJoined)
				}
			}
		}

		start := time.Now()
		fwd := f.stats(ordID, record{
			"joins":     []record{{"alias": "cust", "viaField": "Customer", "type": "inner"}},
			"groupBy":   []string{"cust.Region"},
			"aggregate": []record{{"name": "cnt", "op": "count"}, {"name": "total", "op": "sum", "field": "Amount"}},
			"orderBy":   []record{{"field": "cust.Region", "source": "group"}},
		})
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("5k-row forward join stats took %v, want < 2s", elapsed)
		}
		if len(fwd.Items) != 4 {
			t.Fatalf("5k-row forward join regions = %d, want 4", len(fwd.Items))
		}
		var totalCnt float64
		for _, item := range fwd.Items {
			totalCnt += item["cnt"].(float64)
		}
		if totalCnt != 5000 {
			t.Fatalf("5k-row forward join total count = %v, want 5000", totalCnt)
		}

		start = time.Now()
		back := f.stats(custID, record{
			"joins":     []record{{"alias": "ord", "viaField": "Customer", "direction": "backlink", "fromTable": string(ordID), "type": "inner"}},
			"groupBy":   []string{"Region"},
			"aggregate": []record{{"name": "custCnt", "op": "count"}, {"name": "ordCnt", "op": "count", "field": "ord.Code"}},
		})
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("5k-row backlink join stats took %v, want < 2s", elapsed)
		}
		var sumCust, sumOrd float64
		for _, item := range back.Items {
			sumCust += item["custCnt"].(float64)
			sumOrd += item["ordCnt"].(float64)
		}
		if sumCust != 200 || sumOrd != 5000 {
			t.Fatalf("5k-row backlink totals = cust:%v ord:%v, want 200/5000", sumCust, sumOrd)
		}

		start = time.Now()
		win, err := f.s.Window(f.ctx, wire(t, ordID), wire(t, record{
			"joins":        []record{{"alias": "cust", "viaField": "Customer", "type": "inner"}},
			"sort":         []record{{"field": "cust.Name"}},
			"offset":       100,
			"limit":        20,
			"includeCount": true,
		}))
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("5k-row joined sort window took %v, want < 2s", elapsed)
		}
		if win.Total == nil || *win.Total != 5000 || len(win.Items) != 20 {
			t.Fatalf("5k-row window = total:%v len:%d, want 5000/20", win.Total, len(win.Items))
		}
	})
}

func mustSnapshot(t *testing.T, id base.WorkspaceNodeID, def model.TableDefinition) *table.Snapshot {
	t.Helper()
	raw, err := json.Marshal(def)
	if err != nil {
		t.Fatal(err)
	}
	snap, err := table.Open(id, "test", raw)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestWave1bHavingDateAndCreatedAtNormalization(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := fixture(t, store, h)

		id, _ := f.table("/data/w1b-having-dates.data", `{
			"fields":[
				{"name":"Group","kind":"text","primary":true},
				{"name":"At","kind":"date","config":{"withTime":true}},
				{"name":"Created","kind":"createdAt"}
			]
		}`)
		beforeInsert := time.Now().UTC().Add(-2 * time.Second)
		f.batch("", insert(id,
			record{"Group": "G1", "At": "2025-01-05T15:59:59Z"},
		))
		afterInsert := time.Now().UTC().Add(time.Hour)

		hitDate := f.stats(id, record{
			"groupBy":   []string{"Group"},
			"aggregate": []record{{"name": "mx", "op": "max", "field": "At"}},
			"having":    record{"field": "mx", "op": "gt", "value": "2025-01-05T23:00:00+08:00"},
		})
		if len(hitDate.Items) != 1 {
			t.Fatalf("having timed date with +08:00 offset = %+v, want 1 group", hitDate.Items)
		}

		missDate := f.stats(id, record{
			"groupBy":   []string{"Group"},
			"aggregate": []record{{"name": "mx", "op": "max", "field": "At"}},
			"having":    record{"field": "mx", "op": "gt", "value": "2025-01-06T00:00:00+08:00"},
		})
		if len(missDate.Items) != 0 {
			t.Fatalf("having timed date after max = %+v, want 0 groups", missDate.Items)
		}

		shLoc, err := time.LoadLocation("Asia/Shanghai")
		if err != nil {
			t.Fatal(err)
		}
		hitCreated := f.stats(id, record{
			"groupBy":   []string{"Group"},
			"aggregate": []record{{"name": "mc", "op": "max", "field": "Created"}},
			"having":    record{"field": "mc", "op": "gte", "value": beforeInsert.In(shLoc).Format(time.RFC3339)},
		})
		if len(hitCreated.Items) != 1 {
			t.Fatalf("having createdAt with +08:00 offset = %+v, want 1 group", hitCreated.Items)
		}

		missCreated := f.stats(id, record{
			"groupBy":   []string{"Group"},
			"aggregate": []record{{"name": "mc", "op": "max", "field": "Created"}},
			"having":    record{"field": "mc", "op": "gt", "value": afterInsert.In(shLoc).Format(time.RFC3339)},
		})
		if len(missCreated.Items) != 0 {
			t.Fatalf("having createdAt in future = %+v, want 0 groups", missCreated.Items)
		}
	})
}
