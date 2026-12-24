package db

import "context"

type afterTxKey struct{}

// afterTx is the work queued in one run of a transaction.
type afterTx struct {
	work  []func()
	ended bool
}

// AfterTx runs work once the transaction ctx belongs to has ended, however it ended, and has given its connection back;
// at once when ctx is in none. It is for a write that must outlive a transaction that fails (a refusal's record): made
// inside, it held the transaction's connection while it waited for a second one. A replayed transaction runs the work of
// every attempt, so work is safe to repeat. Transactions under a session lock do not queue: work runs at once there.
func AfterTx(ctx context.Context, work func()) {
	if queue, ok := ctx.Value(afterTxKey{}).(*afterTx); ok && !queue.ended {
		queue.work = append(queue.work, work)
		return
	}
	work()
}

func (q *afterTx) run() {
	q.ended = true // a context that outlived the transaction is in none
	for _, work := range q.work {
		work()
	}
}
