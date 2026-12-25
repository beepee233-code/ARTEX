package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	_ "modernc.org/sqlite"
)

// The fork reads configuration from SQL even when the resolver is disabled.
// Keep these lifecycle tests independent of PostgreSQL and external services.
func useIdleTestDB(t *testing.T, m *Manager) {
	t.Helper()
	conn, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	conn.SetMaxOpenConns(1)
	for _, stmt := range []string{
		"CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT)",
		"CREATE TABLE exploration_nodes (exploration_id INTEGER, kind TEXT, state TEXT)",
	} {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	m.pg = &db.DB{DB: conn}
	for _, task := range m.tasks {
		task.Store = m.pg.Exploration(1)
	}
}

func newIdleTestTask(id, status string, paused, queued bool) *Task {
	return &Task{
		ID:                   id,
		Status:               status,
		Paused:               paused,
		Queued:               queued,
		PlanHeartbeatSeconds: db.MinPlanHeartbeatSeconds,
		notify:               make(chan struct{}, 1),
	}
}

func waitRuntimeExited(t *testing.T, rt *taskRuntime, timeout time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		rt.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for task runtime goroutines to exit (active=%d)", rt.active.Load())
	}
}

// Viewing inactive tasks must not allocate a runtime.
func TestSetActiveDoesNotStartTerminalOrPausedTask(t *testing.T) {
	tasks := map[string]*Task{
		"1": newIdleTestTask("1", "done", false, false),
		"2": newIdleTestTask("2", "failed", false, false),
		"3": newIdleTestTask("3", "timeout", false, false),
		"4": newIdleTestTask("4", "created", true, false),
		"5": newIdleTestTask("5", "created", false, true),
		"6": newIdleTestTask("6", "created", false, false),
	}
	m := &Manager{tasks: tasks}
	useIdleTestDB(t, m)
	e := NewEngine(m)
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return nil, nil })
	s := &Server{m: m, engine: e, ctx: t.Context()}
	t.Cleanup(func() {
		for id := range tasks {
			e.StopTask(id)
		}
	})

	callSetActive := func(id string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"id": id})
		req := httptest.NewRequest(http.MethodPost, "/api/active", strings.NewReader(string(body)))
		rec := httptest.NewRecorder()
		s.setActive(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("setActive(%s) status=%d body=%s", id, rec.Code, rec.Body.String())
		}
	}

	for _, id := range []string{"1", "2", "3", "4", "5"} {
		callSetActive(id)
		if e.Started(id) {
			t.Fatalf("setActive(%s, status=%s, paused=%v, queued=%v) unexpectedly started engine",
				id, tasks[id].Status, tasks[id].Paused, tasks[id].Queued)
		}
		if actual, _ := e.WorkerCounts(tasks[id]); actual != 0 {
			t.Fatalf("setActive(%s) spawned %d workers, want 0", id, actual)
		}
		e.runtimeMu.Lock()
		rt := e.runtimes[id]
		e.runtimeMu.Unlock()
		if rt != nil {
			t.Fatalf("setActive(%s) created taskRuntime, want nil", id)
		}
	}

	// Opening a normal active task still starts its runtime loops.
	callSetActive("6")
	if !e.Started("6") {
		t.Fatal("setActive on active task did not start engine")
	}
	if actual, _ := e.WorkerCounts(tasks["6"]); actual == 0 {
		t.Fatal("setActive on active task did not start workers")
	}
}

// Check the startup decision after reload, without starting the scheduler.
func TestRestoreTaskRuntimesSkipsPausedAndResumeStartsRuntime(t *testing.T) {
	pausedTask := newIdleTestTask("10", "created", true, false)
	queuedTask := newIdleTestTask("11", "created", false, true)
	doneTask := newIdleTestTask("12", "done", false, false)
	activeTask := newIdleTestTask("13", "created", false, false)

	m := &Manager{
		tasks: map[string]*Task{
			pausedTask.ID: pausedTask,
			queuedTask.ID: queuedTask,
			doneTask.ID:   doneTask,
			activeTask.ID: activeTask,
		},
	}
	useIdleTestDB(t, m)
	e := NewEngine(m)
	e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return nil, nil })
	s := &Server{m: m, engine: e, ctx: t.Context()}
	// Simulate persisted pause flag restored on reload.
	e.Pause(pausedTask.ID, agent.AbortPausedOnReload)
	t.Cleanup(func() {
		for id := range m.tasks {
			e.StopTask(id)
		}
	})

	s.startRestoredTasks()

	if e.Started(pausedTask.ID) {
		t.Fatal("restoreTaskRuntimes started loops for a paused task")
	}
	if actual, _ := e.WorkerCounts(pausedTask); actual != 0 {
		t.Fatalf("restoreTaskRuntimes spawned %d workers for paused task, want 0", actual)
	}
	if e.Started(queuedTask.ID) {
		t.Fatal("restoreTaskRuntimes started loops for a queued task")
	}
	if e.Started(doneTask.ID) {
		t.Fatal("restoreTaskRuntimes started loops for a terminal task")
	}
	if !e.Started(activeTask.ID) {
		t.Fatal("restoreTaskRuntimes did not start loops for an active task")
	}

	// Resuming the paused task via startAdmittedTask must start the runtime and clear the pause barrier.
	pausedTask.updateLifecycle(func(st *taskLifecycleState) { st.Paused = false })
	s.startAdmittedTask(pausedTask, "resume")
	if !e.Started(pausedTask.ID) {
		t.Fatal("resuming paused task did not start runtime loops")
	}
	if e.IsPaused(pausedTask.ID) {
		t.Fatal("resuming paused task left pause barrier set")
	}
	if actual, _ := e.WorkerCounts(pausedTask); actual != defaultWorkers {
		t.Fatalf("resumed task worker count = %d, want %d", actual, defaultWorkers)
	}
}

// 3. A task reaching terminal state exits its workerLoop/plannerLoop cleanly (no leaked goroutines)
// and can be cleanly reopened later.
func TestTerminalTransitionExitsRuntimeLoopsAndAllowsReopen(t *testing.T) {
	for _, status := range []string{"done", "failed", "timeout"} {
		t.Run(status, func(t *testing.T) {
			task := newIdleTestTask("20", "running", false, false)
			m := &Manager{tasks: map[string]*Task{task.ID: task}}
			useIdleTestDB(t, m)
			e := NewEngine(m)
			e.debounce = 5 * time.Millisecond
			e.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) {
				return nil, nil
			})
			defer e.StopTask(task.ID)

			e.Run(t.Context(), task)
			if !e.Started(task.ID) {
				t.Fatal("engine did not start task")
			}
			if actual, _ := e.WorkerCounts(task); actual != defaultWorkers {
				t.Fatalf("worker count = %d, want %d", actual, defaultWorkers)
			}
			e.runtimeMu.Lock()
			rt1 := e.runtimes[task.ID]
			e.runtimeMu.Unlock()
			if rt1 == nil {
				t.Fatal("missing taskRuntime after Run")
			}
			// 1 plannerLoop + defaultWorkers workerLoops.
			if got := rt1.active.Load(); got != int64(1+defaultWorkers) {
				t.Fatalf("active goroutines = %d, want %d", got, 1+defaultWorkers)
			}

			// Transition task to terminal status and fire the Manager terminal hook.
			task.updateLifecycle(func(st *taskLifecycleState) { st.Status = status })
			m.notifyTaskTerminal(task.ID, status)

			// Every plannerLoop and workerLoop goroutine must exit promptly.
			waitRuntimeExited(t, rt1, 2*time.Second)

			if e.Started(task.ID) {
				t.Fatal("Started remained true after terminal transition")
			}
			if actual, _ := e.WorkerCounts(task); actual != 0 {
				t.Fatalf("WorkerCounts actual = %d after terminal transition, want 0", actual)
			}
			if got := rt1.active.Load(); got != 0 {
				t.Fatalf("active goroutines after exit = %d, want 0", got)
			}
			if _, ok := e.workerPools.Load(task.ID); ok {
				t.Fatal("terminal task retained its worker pool")
			}
			e.Run(t.Context(), task)
			if e.Started(task.ID) {
				t.Fatal("direct Run restarted a terminal task")
			}

			// Reopening the terminal task must cleanly allocate a new runtime and start loops again.
			task.updateLifecycle(func(st *taskLifecycleState) { st.Status = "running" })
			e.Run(t.Context(), task)
			if !e.Started(task.ID) {
				t.Fatal("reopened task did not restart engine")
			}
			e.runtimeMu.Lock()
			rt2 := e.runtimes[task.ID]
			e.runtimeMu.Unlock()
			if rt2 == nil || rt2 == rt1 || rt2.ctx.Err() != nil {
				t.Fatalf("reopened task did not receive a fresh live runtime (rt1=%p rt2=%p)", rt1, rt2)
			}
			m.notifyTaskTerminal(task.ID, status)
			if !e.Started(task.ID) || rt2.ctx.Err() != nil {
				t.Fatal("late terminal notification stopped a reopened task")
			}
			if actual, _ := e.WorkerCounts(task); actual != defaultWorkers {
				t.Fatalf("reopened worker count = %d, want %d", actual, defaultWorkers)
			}
		})
	}
}

func TestStopTaskWaitsForDrainingRuntime(t *testing.T) {
	const id = "retired"
	e := NewEngine(nil)
	old := e.registerTaskRoutines(t.Context(), id, 1)
	release := make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	e.runTaskRoutine(id, old, func(ctx context.Context) {
		<-ctx.Done()
		<-release
	})
	e.StopTaskLoops(id)
	if old.ctx.Err() == nil {
		t.Fatal("retired runtime was not cancelled")
	}
	current := e.registerTaskRoutines(t.Context(), id, 1)
	e.runTaskRoutine(id, current, func(ctx context.Context) { <-ctx.Done() })
	e.runtimeMu.Lock()
	tracked := len(e.draining[id]) == 1 && e.draining[id][0] == old
	e.runtimeMu.Unlock()
	if !tracked {
		t.Fatal("lost track of a runtime still shutting down")
	}
	done := make(chan struct{})
	go func() {
		e.StopTask(id)
		close(done)
	}()
	waitRuntimeExited(t, current, 2*time.Second)
	select {
	case <-done:
		t.Fatal("deletion returned before the old runtime exited")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("deletion blocked after both runtimes exited")
	}
	e.runtimeMu.Lock()
	defer e.runtimeMu.Unlock()
	if e.runtimes[id] != nil || len(e.draining[id]) != 0 {
		t.Fatal("deletion retained runtime state")
	}
}
