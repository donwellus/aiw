package control

import "time"

const (
	RetainedReason = "pausa global ativa (.aiw/PAUSE)"
	ReleasedReason = "pausa global removida (.aiw/PAUSE ausente)"
)

type RetainedOperation struct {
	OperationID string    `json:"operation_id"`
	Action      string    `json:"action"`
	RunID       string    `json:"run_id"`
	Status      string    `json:"status"`
	Priority    int       `json:"priority,omitempty"`
	RequestedAt time.Time `json:"requested_at"`
	Reason      string    `json:"reason"`
}

type ControlSnapshot struct {
	Paused             bool                `json:"paused"`
	RetainedCount      int                 `json:"retained_count"`
	RetainedOperations []RetainedOperation `json:"retained_operations"`
}

func BuildControlSnapshot(store *OperationStore, paused bool) ControlSnapshot {
	snapshot := ControlSnapshot{Paused: paused, RetainedOperations: []RetainedOperation{}}
	if !paused || store == nil {
		return snapshot
	}
	for _, operation := range queuedOperations(store) {
		snapshot.RetainedOperations = append(snapshot.RetainedOperations, RetainedOperation{
			OperationID: operation.ID,
			Action:      operation.Action,
			RunID:       operation.RunID,
			Status:      StatusQueued,
			Priority:    operation.Priority,
			RequestedAt: operation.RequestedAt,
			Reason:      RetainedReason,
		})
	}
	snapshot.RetainedCount = len(snapshot.RetainedOperations)
	return snapshot
}

func queuedOperations(store *OperationStore) []Operation {
	if store == nil {
		return []Operation{}
	}
	operations, err := store.List(0)
	if err != nil {
		return []Operation{}
	}
	return queuedCanonical(operations)
}
