package server

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
)

// claimProbeConnector blocks each query until cancellation, so the real worker
// loop's claim concurrency can be tested without a running PostgreSQL server.
type claimProbeConnector struct {
	started chan context.Context
}

func (c *claimProbeConnector) Connect(context.Context) (driver.Conn, error) {
	return &claimProbeConn{probe: c}, nil
}
func (*claimProbeConnector) Driver() driver.Driver { return claimProbeDriver{} }

type claimProbeDriver struct{}

func (claimProbeDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("use the probe connector")
}

type claimProbeConn struct{ probe *claimProbeConnector }

func (*claimProbeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("probe only supports QueryContext")
}
func (*claimProbeConn) Close() error { return nil }
func (*claimProbeConn) Begin() (driver.Tx, error) {
	return nil, errors.New("probe does not support transactions")
}
func (c *claimProbeConn) QueryContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(query, "FOR UPDATE SKIP LOCKED") {
		return nil, errors.New("unexpected query in claim probe")
	}
	select {
	case c.probe.started <- ctx:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestWorkerClaimsRunConcurrentlyAndCancel(t *testing.T) {
	const workers = 8
	probe := &claimProbeConnector{started: make(chan context.Context, workers)}
	sqlDB := sql.OpenDB(probe)
	sqlDB.SetMaxOpenConns(workers)
	defer sqlDB.Close()
	task := &Task{ID: "concurrent-claims", Store: (&db.DB{DB: sqlDB}).Exploration(1)}
	e := NewEngine(&Manager{})
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
		return nil, new(agent.Worker)
	})
	pool := &taskWorkerPool{
		task:    task,
		loops:   make(map[string]*workerSlotRuntime, workers),
		desired: make(map[string]WorkerSlot, workers),
	}
	e.workerPools.Store(task.ID, pool)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	for i := range workers {
		slot := WorkerSlot{Name: fmt.Sprintf("work#%d", i+1)}
		pool.loops[slot.Name] = &workerSlotRuntime{}
		pool.desired[slot.Name] = slot
	}
	for _, slot := range pool.desired {
		wg.Go(func() {
			e.workerLoop(ctx, task, slot, &workerSlotRuntime{pool: pool, idleCtx: ctx})
		})
	}
	for i := range workers {
		select {
		case claimCtx := <-probe.started:
			deadline, ok := claimCtx.Deadline()
			if !ok || time.Until(deadline) > workerClaimTimeout {
				t.Fatal("claim query does not have a bounded deadline")
			}
		case <-ctx.Done():
			t.Fatalf("only %d/%d workers entered the claim query concurrently", i, workers)
		}
	}
	// Reading pool metrics must remain possible while claim queries are blocked.
	counts := make(chan [2]int, 1)
	wg.Go(func() {
		actual, target := e.WorkerCounts(task)
		counts <- [2]int{actual, target}
	})
	select {
	case got := <-counts:
		if got != [2]int{workers, workers} {
			t.Fatalf("worker counts=%v", got)
		}
	case <-ctx.Done():
		t.Fatal("worker count query blocked behind running claims")
	}
	cancel()
	wg.Wait()
	if got := e.inflightCount(task.ID); got != 0 {
		t.Fatalf("cancelled claims leaked %d inflight operations", got)
	}
}

// Keep the compile-time checks here so probe changes cannot accidentally fall
// back to database/sql's non-cancellable compatibility query path.
var _ driver.QueryerContext = (*claimProbeConn)(nil)
