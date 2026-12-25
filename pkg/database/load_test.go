package database_test

import (
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/pkg/database"
)

// TestMixedWorkload is an explicitly enabled synthetic load check without performance thresholds; results compare connection strategies, not product capacity.
func TestMixedWorkload(t *testing.T) {
	t.Parallel()
	if os.Getenv("MORNING_TEST_DATABASE_LOAD") != "1" {
		t.Skip("set MORNING_TEST_DATABASE_LOAD=1 for synthetic load")
	}
	backends(t, func(t *testing.T, h *database.Handle) {
		type loadConfig struct {
			ID       string `gorm:"primaryKey"`
			Revision int64
		}
		type loadRun struct {
			ID       string `gorm:"primaryKey"`
			Revision int64
		}
		type loadLog struct {
			ID   string `gorm:"primaryKey"`
			Body string
		}
		if err := h.AutoMigrate(t.Context(), &loadConfig{}, &loadRun{}, &loadLog{}); err != nil {
			t.Fatal(err)
		}
		for i := range 100 {
			key := fmt.Sprint(i)
			if err := h.Write().WithContext(t.Context()).Create(&loadConfig{ID: key}).Error; err != nil {
				t.Fatal(err)
			}
			if err := h.Write().WithContext(t.Context()).Create(&loadRun{ID: key}).Error; err != nil {
				t.Fatal(err)
			}
		}
		// Each worker's 100 operations include 25 writes of each kind; the second round continues updating first-round rows.
		var wantRevisions, wantLogs int64
		for _, sample := range []struct {
			workers         int
			revisions, logs int64
		}{{8, 200, 3200}, {80, 2000, 32000}} {
			concurrency := sample.workers
			t.Run(fmt.Sprint(concurrency), func(t *testing.T) {
				wantRevisions += sample.revisions
				wantLogs += sample.logs
				var mu sync.Mutex
				var latency [4][]time.Duration
				failures := map[database.ErrorKind]int{}
				before := h.Stats()
				start := time.Now()
				var wg sync.WaitGroup
				for worker := range concurrency {
					wg.Go(func() {
						for i := range 100 {
							operation := (worker + i) % 4
							key := fmt.Sprint((worker + i) % 100)
							begin := time.Now()
							var err error
							switch operation {
							case 0:
								_, err = gorm.G[loadConfig](h.Read()).Where("id = ?", key).First(t.Context())
							case 1:
								err = h.Write().WithContext(t.Context()).Model(&loadConfig{}).Where("id = ?", key).Update("revision", gorm.Expr("revision + 1")).Error
							case 2:
								err = h.Write().WithContext(t.Context()).Model(&loadRun{}).Where("id = ?", key).Update("revision", gorm.Expr("revision + 1")).Error
							case 3:
								batch := make([]loadLog, 16)
								for j := range batch {
									batch[j] = loadLog{ID: fmt.Sprintf("%d_%d_%d_%d", concurrency, worker, i, j), Body: "synthetic execution log"}
								}
								err = h.Write().WithContext(t.Context()).Create(&batch).Error
							}
							duration := time.Since(begin)
							mu.Lock()
							latency[operation] = append(latency[operation], duration)
							if err != nil {
								failures[database.Classify(err)]++
							}
							mu.Unlock()
						}
					})
				}
				wg.Wait()
				duration := time.Since(start)
				after := h.Stats()
				t.Logf("workers=%d operations=%d throughput=%.0f/s elapsed=%s writerWait=%s readerWait=%s failures=%v", concurrency, concurrency*100, float64(concurrency*100)/duration.Seconds(), duration, after.Writer.WaitDuration-before.Writer.WaitDuration, after.Reader.WaitDuration-before.Reader.WaitDuration, failures)
				for kind, samples := range latency {
					slices.Sort(samples)
					t.Logf("operation=%s n=%d p50=%s p95=%s p99=%s", []string{"config-read", "config-write", "execution-write", "log-batch16"}[kind], len(samples), samples[(len(samples)-1)*50/100], samples[(len(samples)-1)*95/100], samples[(len(samples)-1)*99/100])
				}
				if len(failures) > 0 {
					t.Fatalf("load errors: %v", failures)
				}
				for _, entity := range []any{&loadConfig{}, &loadRun{}} {
					var result struct{ Count, Revisions int64 }
					if err := h.Read().WithContext(t.Context()).Model(entity).Select("count(*) AS count, sum(revision) AS revisions").Scan(&result).Error; err != nil {
						t.Fatal(err)
					}
					if result.Count != 100 || result.Revisions != wantRevisions {
						t.Fatalf("%T writes lost: %+v; want 100 rows and %d revisions", entity, result, wantRevisions)
					}
				}
				var logs int64
				if err := h.Read().WithContext(t.Context()).Model(&loadLog{}).Count(&logs).Error; err != nil || logs != wantLogs {
					t.Fatalf("log writes = %d, %v; want %d", logs, err, wantLogs)
				}
				if h.Backend() == database.SQLite {
					var files []struct {
						Name string
						File string
					}
					if err := h.Read().WithContext(t.Context()).Raw("PRAGMA database_list").Scan(&files).Error; err != nil {
						t.Fatal(err)
					}
					for _, file := range files {
						if file.Name == "main" {
							info, err := os.Stat(file.File + "-wal")
							if err != nil {
								t.Fatal(err)
							}
							t.Logf("walBytes=%d", info.Size())
						}
					}
				}
			})
		}
	})
}
