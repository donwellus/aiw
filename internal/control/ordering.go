package control

import "sort"

// queueOperationLess define a ordem canônica da fila: prioridade maior
// primeiro; em empate, RequestedAt asc e ID asc (FIFO preservado).
func queueOperationLess(a, b Operation) bool {
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	if !a.RequestedAt.Equal(b.RequestedAt) {
		return a.RequestedAt.Before(b.RequestedAt)
	}
	return a.ID < b.ID
}

func sortQueuedCanonical(operations []Operation) {
	sort.Slice(operations, func(i, j int) bool {
		return queueOperationLess(operations[i], operations[j])
	})
}

func queuedCanonical(operations []Operation) []Operation {
	queued := make([]Operation, 0, len(operations))
	for _, operation := range operations {
		if operation.Status == StatusQueued {
			queued = append(queued, operation)
		}
	}
	sortQueuedCanonical(queued)
	return queued
}
