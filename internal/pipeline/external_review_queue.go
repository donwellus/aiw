package pipeline

import (
	"strings"

	"github.com/donwellus/aiw/internal/source"
)

// externalReviewRequest descreve o que uma passagem entrega ao review externo.
type externalReviewRequest struct {
	Feedback []source.PullRequestFeedback
	// Threads são as threads abertas do PR. Sem elas, uma thread em
	// pending_decision que saiu de Feedback não é reconhecida.
	Threads []source.PullRequestThread
	Origin  passOrigin
	// BlockOnDecision faz NO_ACTION devolver ErrDeliveryPending enquanto houver
	// item em pending_decision. Fica desligado em delivery.merge: auto.
	BlockOnDecision bool
	// FeedbackComplete indica que Feedback e Threads são o retrato completo do
	// PR. Zero (false) significa leitura incompleta/parcial: nada é podado.
	FeedbackComplete bool
}

// externalQueue é a fila de uma passagem. Items traz os itens de Feedback
// (grupo 1) seguidos de Held (grupo 2): threads em pending_decision que o host
// não devolve como feedback, por terem resposta do aiw ou de bot ignorado por
// último.
type externalQueue struct {
	Items []source.PullRequestFeedback
	Held  []source.PullRequestFeedback
	// registered são os IDs de pending_decision no início da passagem.
	registered map[string]bool
	// awaiting são os IDs de Items que já aguardavam decisão: registrados ou
	// réplica nova de uma thread que contém um comentário registrado.
	awaiting map[string]bool
}

func (p *Pipeline) buildExternalQueue(run *RunState, request externalReviewRequest) externalQueue {
	queue := externalQueue{
		Items:      p.pendingExternalFeedback(run, request.Feedback),
		registered: map[string]bool{},
		awaiting:   map[string]bool{},
	}
	for _, id := range p.externalState(run).PendingDecision {
		if strings.TrimSpace(id) != "" {
			queue.registered[id] = true
		}
	}
	if len(queue.registered) == 0 {
		return queue
	}
	byThread := make(map[string]string, len(queue.Items))
	for _, item := range queue.Items {
		if queue.registered[item.ID] {
			queue.awaiting[item.ID] = true
		}
		if strings.TrimSpace(item.ThreadID) != "" {
			byThread[item.ThreadID] = item.ID
		}
	}
	for _, thread := range request.Threads {
		if !threadHasRegistered(thread, queue.registered) {
			continue
		}
		if itemID, ok := byThread[thread.ID]; ok {
			queue.awaiting[itemID] = true
			continue
		}
		if item, ok := p.heldThreadItem(run, thread, queue.registered); ok {
			queue.Held = append(queue.Held, item)
			queue.awaiting[item.ID] = true
		}
	}
	queue.Items = append(queue.Items, queue.Held...)
	return queue
}

func threadHasRegistered(thread source.PullRequestThread, registered map[string]bool) bool {
	for _, comment := range thread.Comments {
		if registered[comment.ID] {
			return true
		}
	}
	return false
}

// heldThreadItem monta o item do grupo 2 com o ID registrado mais recente da
// thread que passa pelos filtros de Processed e de bots.
func (p *Pipeline) heldThreadItem(run *RunState, thread source.PullRequestThread, registered map[string]bool) (source.PullRequestFeedback, bool) {
	for i := len(thread.Comments) - 1; i >= 0; i-- {
		comment := thread.Comments[i]
		if !registered[comment.ID] {
			continue
		}
		item := source.PullRequestFeedback{
			ID:       comment.ID,
			ThreadID: thread.ID,
			Kind:     "review_thread",
			Author:   comment.Author,
			IsBot:    comment.IsBot,
			Body:     thread.Conversation,
			Path:     thread.Path,
			Line:     thread.Line,
		}
		if len(p.pendingExternalFeedback(run, []source.PullRequestFeedback{item})) == 1 {
			return item, true
		}
	}
	return source.PullRequestFeedback{}, false
}

// allRegistered informa se não há novidade: todo item já está em
// pending_decision. Compara pelo ID; réplica nova e item sem ID são novidade.
func (q externalQueue) allRegistered() bool {
	for _, item := range q.Items {
		if !q.registered[item.ID] {
			return false
		}
	}
	return len(q.Items) > 0
}

// unresolved devolve os itens que aguardavam decisão no início da rodada e
// ficaram sem desfecho reconhecido.
func (q externalQueue) unresolved(outcomes map[string]externalItemOutcome) []source.PullRequestFeedback {
	var out []source.PullRequestFeedback
	for _, item := range q.Items {
		if _, ok := outcomes[item.ID]; !ok && q.awaiting[item.ID] {
			out = append(out, item)
		}
	}
	return out
}

// prunePendingDecision remove de pending_decision os IDs que saíram do PR,
// mantendo a ordem, e limpa as chaves correspondentes (além de órfãs) do mapa
// de motivos. Devolve true se a lista ou o mapa mudou.
func (p *Pipeline) prunePendingDecision(run *RunState, open []source.PullRequestFeedback) bool {
	state := p.externalState(run)
	present := make(map[string]bool, len(open))
	for _, item := range open {
		if strings.TrimSpace(item.ID) != "" {
			present[item.ID] = true
		}
	}
	changed := false
	kept := make([]string, 0, len(state.PendingDecision))
	for _, id := range state.PendingDecision {
		if present[id] {
			kept = append(kept, id)
		} else {
			changed = true
		}
	}
	if len(kept) == 0 {
		state.PendingDecision = nil
	} else {
		state.PendingDecision = kept
	}
	if len(state.PendingDecisionReasons) > 0 {
		keptSet := make(map[string]bool, len(state.PendingDecision))
		for _, id := range state.PendingDecision {
			keptSet[id] = true
		}
		nextReasons := make(map[string]string, len(keptSet))
		for id, reason := range state.PendingDecisionReasons {
			if !keptSet[id] {
				changed = true
				continue
			}
			if reason != PendingDecisionReasonLimit && reason != PendingDecisionReasonDecision {
				changed = true
				continue
			}
			nextReasons[id] = reason
		}
		if len(nextReasons) == 0 {
			state.PendingDecisionReasons = nil
		} else {
			state.PendingDecisionReasons = nextReasons
		}
	} else if len(state.PendingDecisionReasons) != 0 {
		state.PendingDecisionReasons = nil
	}
	if len(state.PendingDecision) == 0 && state.PendingDecisionReasons != nil {
		state.PendingDecisionReasons = nil
	}
	return changed
}
