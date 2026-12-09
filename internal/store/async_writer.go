package store

import (
	"database/sql"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// AsyncWriter batches low-value inserts (usage, chat archive) on a background
// goroutine. Correctness-sensitive writes (memory, quota, task state, delivery
// status) stay synchronous.
type AsyncWriter struct {
	db      *DB
	queue   chan queuedWrite
	quit    chan struct{}
	done    chan struct{}
	mu      sync.Mutex
	closed  bool
	dropped atomic.Int64
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// writeOp runs inside a transaction. In split mode usage and archive live in
// different files, so every queued write carries its own target handle.
type writeOp func(execer) error

type queuedWrite struct {
	db *sql.DB
	op writeOp
}

const (
	asyncQueueSize   = 4096
	asyncBatchSize   = 200
	asyncFlushPeriod = time.Second
)

func newAsyncWriter(db *DB) *AsyncWriter {
	w := &AsyncWriter{
		db:    db,
		queue: make(chan queuedWrite, asyncQueueSize),
		quit:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	safego.SafeGoLoop("async_writer:newAsyncWriter:run", func() { w.run() })
	return w
}

// Submit enqueues an operation. After Close it runs synchronously so the write
// is not lost; a full queue also falls back to synchronous execution.
func (w *AsyncWriter) Submit(qdb *sql.DB, op writeOp) {
	if w == nil || op == nil {
		return
	}
	if qdb == nil {
		qdb = w.db.db
	}
	enqueued := false
	w.mu.Lock()
	if !w.closed {
		select {
		case w.queue <- queuedWrite{db: qdb, op: op}:
			enqueued = true
		default:
		}
	}
	w.mu.Unlock()
	if enqueued {
		return
	}
	if err := op(qdb); err != nil {
		log.Printf("[store] async fallback write failed: %v", err)
	}
}

// Close stops accepting work, drains the queue and waits up to timeout.
func (w *AsyncWriter) Close(timeout time.Duration) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	close(w.quit)
	w.mu.Unlock()

	select {
	case <-w.done:
	case <-time.After(timeout):
		log.Printf("[store] async writer drain timed out, dropped %d queued item(s)", w.dropped.Load()+int64(len(w.queue)))
	}
}

func (w *AsyncWriter) run() {
	ticker := time.NewTicker(asyncFlushPeriod)
	defer ticker.Stop()
	batch := make([]queuedWrite, 0, asyncBatchSize)

	flush := func() {
		if len(batch) == 0 {
			return
		}
		grouped := make(map[*sql.DB][]writeOp)
		order := make([]*sql.DB, 0, 2)
		for _, item := range batch {
			if _, ok := grouped[item.db]; !ok {
				order = append(order, item.db)
			}
			grouped[item.db] = append(grouped[item.db], item.op)
		}
		for _, target := range order {
			ops := grouped[target]
			tx, err := target.Begin()
			if err != nil {
				w.dropped.Add(int64(len(ops)))
				log.Printf("[store] async batch begin failed, %d item(s) dropped: %v", len(ops), err)
				continue
			}
			for _, op := range ops {
				if err := op(tx); err != nil {
					log.Printf("[store] async batch item failed: %v", err)
				}
			}
			if err := tx.Commit(); err != nil {
				w.dropped.Add(int64(len(ops)))
				log.Printf("[store] async batch commit failed, %d item(s) dropped: %v", len(ops), err)
			}
		}
		batch = batch[:0]
	}

	for {
		select {
		case item := <-w.queue:
			batch = append(batch, item)
			if len(batch) >= asyncBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		case <-w.quit:
			for {
				select {
				case item := <-w.queue:
					batch = append(batch, item)
					if len(batch) >= asyncBatchSize {
						flush()
					}
				default:
					flush()
					close(w.done)
					return
				}
			}
		}
	}
}
