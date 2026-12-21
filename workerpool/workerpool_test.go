package workerpool

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// go test -v ./workerpool -run '^TestRunLimitsConcurrency$'
func TestRunLimitsConcurrency(t *testing.T) {
	const workers = 3

	tasks := make([]Task, 10)
	started := make(chan struct{}, len(tasks))
	release := make(chan struct{})
	var active int32
	var peak int32

	for i := range tasks {
		tasks[i] = func(ctx context.Context) error {
			current := atomic.AddInt32(&active, 1)
			updatePeak(&peak, current)
			started <- struct{}{}
			<-release
			atomic.AddInt32(&active, -1)
			return nil
		}
	}

	done := make(chan error, 1)
	go func() {
		done <- Run(context.Background(), workers, tasks)
	}()

	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()

	for i := 0; i < workers; i++ {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("workers did not start in time")
		}
	}

	select {
	case <-started:
		t.Fatal("more tasks started than the worker limit")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	released = true

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run() did not finish in time")
	}

	if got := atomic.LoadInt32(&peak); got != workers {
		t.Errorf("peak concurrency = %d, want %d", got, workers)
	}
}

// go test -v ./workerpool -run '^TestRunExecutesEveryTaskOnce$'
func TestRunExecutesEveryTaskOnce(t *testing.T) {
	const taskCount = 32

	var calls [taskCount]int32
	tasks := make([]Task, taskCount)
	for i := range tasks {
		index := i
		tasks[i] = func(ctx context.Context) error {
			atomic.AddInt32(&calls[index], 1)
			return nil
		}
	}

	if err := Run(context.Background(), 4, tasks); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	for i := range calls {
		if got := atomic.LoadInt32(&calls[i]); got != 1 {
			t.Errorf("task %d ran %d times, want 1", i, got)
		}
	}
}

// go test -v ./workerpool -run '^TestRunCollectsErrorsInInputOrder$'
func TestRunCollectsErrorsInInputOrder(t *testing.T) {
	first := errors.New("first")
	second := errors.New("second")
	third := errors.New("third")

	tasks := []Task{
		func(ctx context.Context) error {
			time.Sleep(30 * time.Millisecond)
			return first
		},
		func(ctx context.Context) error {
			time.Sleep(20 * time.Millisecond)
			return second
		},
		func(ctx context.Context) error {
			return nil
		},
		func(ctx context.Context) error {
			time.Sleep(10 * time.Millisecond)
			return third
		},
	}

	err := Run(context.Background(), 4, tasks)

	var got Errors
	if !errors.As(err, &got) {
		t.Fatalf("Run() error = %v, want workerpool.Errors", err)
	}

	want := []error{first, second, third}
	if len(got) != len(want) {
		t.Fatalf("Run() returned %d errors, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("error %d = %v, want %v", i, got[i], want[i])
		}
	}
	if !errors.Is(err, second) {
		t.Error("aggregated error does not match a contained error")
	}
}

// go test -v ./workerpool -run '^TestRunRecoversPanic$'
func TestRunRecoversPanic(t *testing.T) {
	panicValue := errors.New("boom")
	tasks := []Task{
		func(ctx context.Context) error {
			panic(panicValue)
		},
		func(ctx context.Context) error {
			return nil
		},
	}

	err := Run(context.Background(), 2, tasks)

	var panicErr *PanicError
	if !errors.As(err, &panicErr) {
		t.Fatalf("Run() error = %v, want *workerpool.PanicError", err)
	}
	if panicErr.TaskIndex != 0 {
		t.Errorf("panic task index = %d, want 0", panicErr.TaskIndex)
	}
	if panicErr.Value != panicValue {
		t.Errorf("panic value = %v, want %v", panicErr.Value, panicValue)
	}
	if len(panicErr.Stack) == 0 {
		t.Error("panic error stack is empty")
	}
	if !errors.Is(err, panicValue) {
		t.Error("panic error does not unwrap to its panic value")
	}
}

// go test -v ./workerpool -run '^TestRunRejectsNilTask$'
func TestRunRejectsNilTask(t *testing.T) {
	err := Run(context.Background(), 1, []Task{nil})
	if err == nil {
		t.Fatal("Run() error = nil, want nil task error")
	}
	if !strings.Contains(err.Error(), "task 0 is nil") {
		t.Errorf("Run() error = %q, want it to identify the nil task", err)
	}
}

// go test -v ./workerpool -run '^TestRunStopsDispatchingAfterCancellation$'
func TestRunStopsDispatchingAfterCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	release := make(chan struct{})
	var secondCalls int32

	tasks := []Task{
		func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			<-release
			return ctx.Err()
		},
		func(ctx context.Context) error {
			atomic.AddInt32(&secondCalls, 1)
			return nil
		},
	}

	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, 1, tasks)
	}()

	select {
	case <-started:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("first task did not start in time")
	}

	cancel()

	select {
	case err := <-done:
		close(release)
		t.Fatalf("Run() returned before the running task exited: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	close(release)

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Run() error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run() did not finish in time")
	}

	if got := atomic.LoadInt32(&secondCalls); got != 0 {
		t.Errorf("second task ran %d times after cancellation, want 0", got)
	}
}

// go test -v ./workerpool -run '^TestRunWithCanceledContext$'
func TestRunWithCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var calls int32
	err := Run(ctx, 2, []Task{
		func(ctx context.Context) error {
			atomic.AddInt32(&calls, 1)
			return nil
		},
	})

	if !errors.Is(err, context.Canceled) {
		t.Errorf("Run() error = %v, want context.Canceled", err)
	}
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Errorf("task ran %d times with a canceled context, want 0", got)
	}
}

// go test -v ./workerpool -run '^TestRunValidatesArguments$'
func TestRunValidatesArguments(t *testing.T) {
	if err := Run(context.Background(), 0, nil); !errors.Is(err, ErrInvalidWorkers) {
		t.Errorf("Run() error = %v, want ErrInvalidWorkers", err)
	}

	if err := Run(context.Background(), -1, nil); !errors.Is(err, ErrInvalidWorkers) {
		t.Errorf("Run() error = %v, want ErrInvalidWorkers", err)
	}

	if err := Run(context.Background(), 1, nil); err != nil {
		t.Errorf("Run() with no tasks error = %v, want nil", err)
	}

	if err := Run(nil, 1, []Task{func(ctx context.Context) error {
		return nil
	}}); err != nil {
		t.Errorf("Run() with a nil context error = %v, want nil", err)
	}
}

func updatePeak(peak *int32, value int32) {
	for {
		current := atomic.LoadInt32(peak)
		if value <= current || atomic.CompareAndSwapInt32(peak, current, value) {
			return
		}
	}
}
