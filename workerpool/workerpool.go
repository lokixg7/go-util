// Package workerpool provides bounded concurrent execution for a batch of
// tasks.
package workerpool

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
)

// ErrInvalidWorkers is returned when Run is called with a non-positive worker
// count.
var ErrInvalidWorkers = errors.New("workerpool: workers must be greater than zero")

// Task is a unit of work executed by Run.
type Task func(ctx context.Context) error

// PanicError reports a panic recovered from a task.
type PanicError struct {
	TaskIndex int
	Value     interface{}
	Stack     []byte
}

// Error implements the error interface.
func (e *PanicError) Error() string {
	return fmt.Sprintf("workerpool: task %d panicked: %v", e.TaskIndex, e.Value)
}

// Unwrap returns the panic value when it is an error.
func (e *PanicError) Unwrap() error {
	err, _ := e.Value.(error)
	return err
}

// Errors contains multiple task errors in task input order.
type Errors []error

// Error implements the error interface.
func (e Errors) Error() string {
	if len(e) == 0 {
		return "workerpool: no errors"
	}

	var b strings.Builder
	b.WriteString("workerpool: tasks failed")
	for _, err := range e {
		b.WriteString("; ")
		if err == nil {
			b.WriteString("<nil>")
			continue
		}
		b.WriteString(err.Error())
	}
	return b.String()
}

// Is reports whether any contained error matches target.
func (e Errors) Is(target error) bool {
	for _, err := range e {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// As finds the first contained error matching target.
func (e Errors) As(target interface{}) bool {
	for _, err := range e {
		if errors.As(err, target) {
			return true
		}
	}
	return false
}

// Run executes tasks with at most workers tasks running concurrently.
//
// Tasks continue to run after another task returns an error. Errors are
// returned in task input order, and a panic in a task is recovered and returned
// as a *PanicError.
//
// When ctx is canceled, Run stops dispatching new tasks, waits for running
// tasks to return, and includes the context error in its result. A nil ctx is
// treated as context.Background().
func Run(ctx context.Context, workers int, tasks []Task) error {
	if workers <= 0 {
		return ErrInvalidWorkers
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if len(tasks) == 0 {
		return nil
	}
	if workers > len(tasks) {
		workers = len(tasks)
	}

	taskErrs := make([]error, len(tasks))
	jobs := make(chan int)

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()

			for index := range jobs {
				if ctx.Err() != nil {
					continue
				}
				taskErrs[index] = runTask(ctx, index, tasks[index])
			}
		}()
	}

dispatch:
	for index := range tasks {
		if ctx.Err() != nil {
			break
		}

		select {
		case <-ctx.Done():
			break dispatch
		case jobs <- index:
		}
	}

	close(jobs)
	wg.Wait()

	var errs []error
	for _, err := range taskErrs {
		if err != nil {
			errs = append(errs, err)
		}
	}

	if ctxErr := ctx.Err(); ctxErr != nil && !containsError(errs, ctxErr) {
		errs = append(errs, ctxErr)
	}

	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	default:
		return Errors(errs)
	}
}

func runTask(ctx context.Context, index int, task Task) (err error) {
	if task == nil {
		return fmt.Errorf("workerpool: task %d is nil", index)
	}

	completed := false
	defer func() {
		if !completed {
			err = &PanicError{
				TaskIndex: index,
				Value:     recover(),
				Stack:     debug.Stack(),
			}
		}
	}()

	err = task(ctx)
	completed = true
	return err
}

func containsError(errs []error, target error) bool {
	for _, err := range errs {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}
