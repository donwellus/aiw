package control

// QueuedControl descreve a primeira operação queued de uma run na fila.
type QueuedControl struct {
	Position    int
	Action      string
	OperationID string
	Priority    int
}

// QueuedByRun devolve, por run_id, a primeira operação queued na ordem canônica
// da fila (Priority desc, RequestedAt asc, desempate por ID). A posição é o
// índice global 1-based e inclui operações sem RunID, que consomem posição mas
// não entram no mapa. Store nulo ou erro de leitura degradam para mapa vazio.
func QueuedByRun(store *OperationStore) map[string]QueuedControl {
	result := make(map[string]QueuedControl)
	for index, operation := range queuedOperations(store) {
		if operation.RunID == "" {
			continue
		}
		if _, exists := result[operation.RunID]; exists {
			continue
		}
		result[operation.RunID] = QueuedControl{
			Position:    index + 1,
			Action:      operation.Action,
			OperationID: operation.ID,
			Priority:    operation.Priority,
		}
	}
	return result
}
