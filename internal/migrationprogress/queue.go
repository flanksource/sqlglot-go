package migrationprogress

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/flanksource/clicky/task"
)

type TableChanges struct {
	Inserts, Updates, Deletes int
}

const (
	TableTasks    = "Tables"
	SchemaChanges = "Schema changes"
)

type QueueItem struct {
	ID, Name, Phase string
	File            string
	Files           int
	SourceLines     int
	Changes         *TableChanges
}

type QueueStatus struct {
	QueueItem
	Status          task.Status
	Description     string
	Duration        time.Duration
	Progress, Total int
}

type QueueSnapshot struct {
	Title  string
	Items  []QueueStatus
	Active int
}

type Queue struct {
	mu     sync.Mutex
	title  string
	items  []QueueItem
	tasks  map[string]*task.Task
	active string
}

type queueKey struct{}

func WithQueue(ctx context.Context, q *Queue) context.Context {
	return context.WithValue(ctx, queueKey{}, q)
}

func QueueFromContext(ctx context.Context) *Queue {
	q, _ := ctx.Value(queueKey{}).(*Queue)
	return q
}

func (q *Queue) SetItems(title string, items []QueueItem) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.title, q.items = title, slices.Clone(items)
	q.tasks = make(map[string]*task.Task, len(items))
	q.active = ""
}

func (q *Queue) Track(id string, current *task.Task) {
	if q == nil || current == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.tasks[id] = current
	if current.Status() == task.StatusRunning {
		q.active = id
	}
}

func (q *Queue) SetTableChanges(id, name string, changes TableChanges) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.items {
		if q.items[i].ID == id {
			q.items[i].Name = name
			q.items[i].Changes = &changes
			return
		}
	}
}

func (q *Queue) Len() int {
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

func (q *Queue) Snapshot() QueueSnapshot {
	result := QueueSnapshot{Active: -1}
	if q == nil {
		return result
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	result.Title = q.title
	result.Items = make([]QueueStatus, len(q.items))
	for i, item := range q.items {
		row := QueueStatus{QueueItem: item, Status: task.StatusPending}
		if current := q.tasks[item.ID]; current != nil {
			row.Status, row.Duration = current.Status(), current.Duration()
			row.Progress, row.Total = current.Progress()
			row.Description = current.Description()
		}
		if item.ID == q.active {
			result.Active = i
		}
		result.Items[i] = row
	}
	return result
}
