package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/donwellus/aiw/internal/ci"
	"github.com/donwellus/aiw/internal/clean"
	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/control"
	"github.com/donwellus/aiw/internal/daemonrestart"
	"github.com/donwellus/aiw/internal/daemonstart"
	"github.com/donwellus/aiw/internal/daemonstop"
	"github.com/donwellus/aiw/internal/draining"
	"github.com/donwellus/aiw/internal/pipeline"
	"github.com/donwellus/aiw/internal/process"
	"github.com/donwellus/aiw/internal/report"
	"github.com/donwellus/aiw/internal/runview"
	"github.com/donwellus/aiw/internal/source"
	"github.com/donwellus/aiw/internal/sources"
	"github.com/donwellus/aiw/internal/taskcreate"
	"github.com/donwellus/aiw/internal/worktree"
)

func toolDefinitions(allowWrite bool) []map[string]any {
	readOnly := map[string]any{
		"readOnlyHint":    true,
		"destructiveHint": false,
		"idempotentHint":  true,
		"openWorldHint":   false,
	}
	tools := []map[string]any{
		{
			"name":        "situation",
			"title":       "Situação completa",
			"description": "Snapshot determinístico de daemon, capacidade, fila, runs ativas/pausadas, operações, claims e alertas.",
			"inputSchema": objectSchema(map[string]any{}),
			"annotations": readOnly,
		},
		{
			"name":        "status",
			"title":       "Status do aiw",
			"description": "Resumo do estado atual: pausa global, contagem por status, tarefas ativas (inclui failed/blocked), claims e alertas.",
			"inputSchema": objectSchema(map[string]any{}),
			"annotations": readOnly,
		},
		{
			"name":        "report",
			"title":       "Relatório do aiw",
			"description": "Relatório completo read-only de tarefas, runs, custos, claims e alertas. Use quando o humano pedir report, relatório, panorama ou resumo geral; summary_only retorna a visão rápida.",
			"inputSchema": objectSchema(map[string]any{
				"summary_only": map[string]any{"type": "boolean", "description": "Retorna apenas resumo e alertas"},
			}),
			"annotations": readOnly,
		},
		{
			"name":        "ci_status",
			"title":       "Status da correção de CI",
			"description": "Mostra o estado do loop de correção de CI de uma run, incluindo blockers e feedback humano.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string", "description": "ID da run"},
			}, "run_id"),
			"annotations": readOnly,
		},
		{
			"name":        "ci_log",
			"title":       "Log de falha de CI",
			"description": "Expõe somente leitura o log de falha de CI de uma run, com metadados de check/run/job/URL. Lê o log persistido e, se ausente, pode buscar sob demanda (fetch=true) sem alterar o estado.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":    map[string]any{"type": "string", "description": "ID da run"},
				"check":     map[string]any{"type": "string", "description": "Nome do check; default CIFix.LastCheck ou o único check persistido"},
				"fetch":     map[string]any{"type": "boolean", "description": "Busca sob demanda quando não há log persistido", "default": true},
				"max_bytes": map[string]any{"type": "integer", "minimum": 1024, "maximum": ci.HardMaxLogBytes, "default": ci.DefaultMaxLogBytes},
			}, "run_id"),
			"annotations": readOnly,
		},
		{
			"name":        "runs",
			"title":       "Listar runs",
			"description": "Lista runs registradas, mais recentes primeiro.",
			"inputSchema": objectSchema(map[string]any{
				"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 20},
				"status": map[string]any{"type": "string", "description": "Filtra por status exato"},
				"all":    map[string]any{"type": "boolean", "description": "Inclui tentativas antigas/superadas"},
			}),
			"annotations": readOnly,
		},
		{
			"name":        "run_show",
			"title":       "Detalhar run",
			"description": "Mostra run.json (incluindo scope_amendments quando presentes) e os últimos eventos de uma execução, incluindo branch_sync e branch_sync_action quando houver estado de sync de branch.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":       map[string]any{"type": "string", "description": "ID da run"},
				"events_limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 20},
			}, "run_id"),
			"annotations": readOnly,
		},
		{
			"name":        "events",
			"title":       "Eventos recentes",
			"description": "Lista eventos recentes de uma run ou de todas as runs.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string", "description": "Opcional: limita a uma run"},
				"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 20},
			}),
			"annotations": readOnly,
		},
		{
			"name":        "daemon_status",
			"title":       "Status do daemon",
			"description": "Mostra se o daemon está ativo, seu heartbeat e se há drain em andamento.",
			"inputSchema": objectSchema(map[string]any{}),
			"annotations": readOnly,
		},
		{
			"name":        "update_status",
			"title":       "Diagnóstico de atualização do AIW",
			"description": "Diagnóstico read-only do binário, daemon, config e origin/main do AIW. Apenas informa; não executa build, reinício nem atualização.",
			"inputSchema": objectSchema(map[string]any{}),
			"annotations": readOnly,
		},
		{
			"name":        "daemon_start",
			"title":       "Iniciar daemon",
			"description": "Inicia um daemon em background usando o root/config do repositório principal, após confirmação. Sessões em worktree AIW usam o repo principal. Falha se já houver daemon ativo e espera o heartbeat antes de retornar.",
			"inputSchema": objectSchema(map[string]any{
				"confirm":          map[string]any{"type": "boolean", "description": "Confirmação explícita do start"},
				"workers":          map[string]any{"type": "integer", "minimum": 1, "description": "Workers; default do config"},
				"control_workers":  map[string]any{"type": "integer", "minimum": 1, "description": "Operações de controle em paralelo; default do config"},
				"interval_seconds": map[string]any{"type": "integer", "minimum": 1, "default": 60},
				"source":           map[string]any{"type": "string", "description": "Fonte; default do config"},
				"repo":             map[string]any{"type": "string", "description": "Repositório alvo da execução; não altera o root/config do estado"},
				"engine":           map[string]any{"type": "string", "description": "Engine para todos os estágios"},
				"budget_usd":       map[string]any{"type": "number", "minimum": 0},
				"max_tasks":        map[string]any{"type": "integer", "minimum": 0},

				"auto":            map[string]any{"type": "boolean", "description": "Aprova gates automaticamente"},
				"no_write_back":   map[string]any{"type": "boolean"},
				"force":           map[string]any{"type": "boolean"},
				"status_addr":     map[string]any{"type": "string", "description": "Endereço HTTP de /healthz e /status"},
				"webhook_addr":    map[string]any{"type": "string", "description": "Endereço HTTP de webhooks GitHub"},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 10, "maximum": 600, "description": "Tempo máximo aguardando heartbeat"},
			}, "confirm"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false},
		},
		{
			"name":        "daemon_restart",
			"title":       "Reiniciar daemon",
			"description": "Solicita restart gracioso do daemon. Exige confirm=true; o novo processo só sobe depois que o antigo drenar runs até o fim da chamada de engine em andamento e concluir operações de controle em voo. Use force=true para encerrar o antigo imediatamente, sem drenar; timeout_seconds limita o drain e, sem force, um timeout mantém o daemon antigo vivo. Sem timeout_seconds vale defaults.drain_timeout e, sem ele, 15m. Use cancel=true (com confirm=true) para cancelar um restart gracioso em andamento mantendo o daemon atual vivo: remove o drain, não inicia novo daemon, não desfaz config apply e retoma apenas runs pausadas por essa drenagem. cancel=true não pode ser combinado com force, timeout_seconds ou overrides; recusa sem restart ativo, drain de daemon_stop e daemon antigo já encerrado/concluído.",
			"inputSchema": objectSchema(map[string]any{
				"confirm":          map[string]any{"type": "boolean", "description": "Confirmação explícita do restart (ou do cancelamento)"},
				"cancel":           map[string]any{"type": "boolean", "description": "Cancela um restart gracioso em andamento mantendo o daemon atual vivo; exige confirm=true e não pode ser combinado com force, timeout_seconds ou overrides"},
				"workers":          map[string]any{"type": "integer", "minimum": 1, "description": "Workers; default do config"},
				"interval_seconds": map[string]any{"type": "integer", "minimum": 1, "description": "Intervalo; default do config"},
				"engine":           map[string]any{"type": "string", "description": "Engine para todos os estágios (opcional)"},
				"budget_usd":       map[string]any{"type": "number", "exclusiveMinimum": 0},
				"max_tasks":        map[string]any{"type": "integer", "minimum": 0},
				"source":           map[string]any{"type": "string"},
				"force":            map[string]any{"type": "boolean"},
				"timeout_seconds":  map[string]any{"type": "integer", "minimum": 30, "maximum": 3600, "description": "Timeout total para drain e start; default: defaults.drain_timeout (15m sem o campo)"},
			}, "confirm"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false},
		},
		{
			"name":        "daemon_stop",
			"title":       "Parar daemon",
			"description": "Encerra o daemon drenando por padrão, após confirmação. Retorna o snapshot `active_runs` (tarefa, run, estágio, status, elapsed e delivery), as `queued_tasks` e as `transitions` de estágio observadas durante o drain, além de pid/drained/forced/timed_out/elapsed/removed_state. O drain aguarda runs até o fim da chamada de engine em andamento e operações de controle em voo. Use force para encerrar imediatamente e timeout_seconds para limitar o drain; sem force, o timeout mantém o daemon vivo. Sem timeout_seconds vale defaults.drain_timeout e, sem ele, 5m.",
			"inputSchema": objectSchema(map[string]any{
				"confirm":         map[string]any{"type": "boolean", "description": "Confirmação explícita do stop"},
				"force":           map[string]any{"type": "boolean", "description": "Encerra sem aguardar o drain"},
				"timeout_seconds": map[string]any{"type": "integer", "minimum": 10, "maximum": 3600, "description": "Espera máxima do drain; default: defaults.drain_timeout (5m sem o campo)"},
			}, "confirm"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": true},
		},
		{
			"name":        "operations",
			"title":       "Listar operações",
			"description": "Lista operações assíncronas de controle, mais recentes primeiro.",
			"inputSchema": objectSchema(map[string]any{
				"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": 20},
			}),
			"annotations": readOnly,
		},
		{
			"name":        "operation_show",
			"title":       "Detalhar operação",
			"description": "Mostra o estado e o resultado de uma operação assíncrona; use os operation_id de result.runs para acompanhar cada filha de resume_all.",
			"inputSchema": objectSchema(map[string]any{
				"operation_id": map[string]any{"type": "string", "description": "ID retornado por resume"},
			}, "operation_id"),
			"annotations": readOnly,
		},
		{
			"name":        "questions",
			"title":       "Perguntas da run",
			"description": "Lê questions.md e intake.md de uma run que precisa de input.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string"},
			}, "run_id"),
			"annotations": readOnly,
		},
		{
			"name":        "diff",
			"title":       "Diff da run",
			"description": "Retorna o diff.patch de uma run para revisão humana, com limite de caracteres.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":    map[string]any{"type": "string"},
				"max_chars": map[string]any{"type": "integer", "minimum": 1000, "maximum": 500000, "default": 60000},
			}, "run_id"),
			"annotations": readOnly,
		},
		{
			"name":        "clean_preview",
			"title":       "Prévia de limpeza",
			"description": "Mostra o que o aiw clean removeria, sem alterar nada.",
			"inputSchema": cleanSchema(false),
			"annotations": readOnly,
		},
		{
			"name":        "refine_preview",
			"title":       "Prévia de refine",
			"description": "Mostra o feedback, o alvo e o impacto do refine sem enfileirar nem alterar a run.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":   map[string]any{"type": "string"},
				"target":   map[string]any{"type": "string", "enum": []string{"intake", "spec", "plan"}, "description": "Artefato mais antigo invalidado"},
				"feedback": map[string]any{"type": "string", "description": "Texto proposto para o refine"},
			}, "run_id", "target", "feedback"),
			"annotations": readOnly,
		},
		{
			"name":        "review_decision_preview",
			"title":       "Prévia de decisão de review externo",
			"description": "Valida decisões humanas por item (ACCEPT/REJECT/DEFER) em pending_decision, lê o review do host, gera e persiste preview de emenda de spec/plano em diretório isolado, sem aplicar nem alterar a run.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string", "description": "ID da run pausada em deliver"},
				"decisions": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"item_id":    map[string]any{"type": "string"},
							"decision":   map[string]any{"type": "string", "enum": []string{"ACCEPT", "REJECT", "DEFER"}},
							"reason":     map[string]any{"type": "string"},
							"decided_by": map[string]any{"type": "string"},
						},
						"required": []string{"item_id", "decision", "reason"},
					},
				},
			}, "run_id", "decisions"),
			"annotations": readOnly,
		},
		{
			"name":        "scope_preview",
			"title":       "Prévia de emenda de escopo",
			"description": "Mostra bloqueador atual, diff, paths fora de spec/plano, partes/checkpoints afetados e o que será resetado no review, sem alterar a run. Exige run pausada em review.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":   map[string]any{"type": "string"},
				"feedback": map[string]any{"type": "string", "description": "Justificativa humana da emenda"},
				"paths":    map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string"}, "description": "Arquivos/paths/globs autorizados fora de spec/plano"},
			}, "run_id", "feedback", "paths"),
			"annotations": readOnly,
		},
		{
			"name":        "sources",
			"title":       "Fontes configuradas",
			"description": "Lista fontes configuradas, a fonte ativa e quais suportam criação de tarefas.",
			"inputSchema": objectSchema(map[string]any{}),
			"annotations": readOnly,
		},
		{
			"name":        "prepare_issue",
			"title":       "Preparar issue",
			"description": "Valida e formata um draft de issue sem criar nada; retorna campos faltantes e preview_id.",
			"inputSchema": issueDraftSchema(false),
			"annotations": readOnly,
		},
		{
			"name":        "config_get",
			"title":       "Ler config redigido",
			"description": "Retorna o config atual redigido, com path, hash, estado do daemon e restart_required.",
			"inputSchema": objectSchema(map[string]any{}),
			"annotations": readOnly,
		},
		{
			"name":        "config_preview",
			"title":       "Prévia de alteração do config",
			"description": "Valida um patch tipado do config e retorna diff, hashes, runs ativas e restart_required sem aplicar nada.",
			"inputSchema": objectSchema(map[string]any{
				"set": map[string]any{"type": "object", "additionalProperties": true, "description": "Mapa path → valor"},
			}, "set"),
			"annotations": readOnly,
		},
	}
	if !allowWrite {
		return tools
	}
	return append(tools,
		map[string]any{
			"name":        "pause",
			"title":       "Pausar",
			"description": "Pausa uma run ou todo o projeto (sem run_id). A run para antes da próxima chamada de engine; a chamada em andamento termina.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string", "description": "Opcional: pausa só esta run"},
				"reason": map[string]any{"type": "string", "description": "Motivo da pausa"},
			}),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true},
		},
		map[string]any{
			"name":        "unpause",
			"title":       "Remover pausa global",
			"description": "Remove somente a pausa global; não retoma nenhuma run pausada.",
			"inputSchema": objectSchema(map[string]any{}),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true},
		},
		map[string]any{
			"name":        "merge",
			"title":       "Mergear PR ou entrega local",
			"description": "Respeita delivery.merge: auto faz o merge direto do PR; manual apenas reconcilia um PR já MERGED (PR aberto retorna pendência); delegated processa review/CI e arma o auto-merge nativo quando aprovado, mantendo a task pendente até o host mergear. Sem PR, integra a branch na main local. Requer daemon ativo.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string", "description": "ID da run"},
				"pr_url": map[string]any{"type": "string", "description": "URL do PR existente; se omitida, usa run.PRURL"},
			}, "run_id"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "sync_branch",
			"title":       "Sincronizar branch da run",
			"description": "Atualiza a branch de uma run pausada com origin/<default> (merge ou rebase) e atualiza run.json após o push. Requer daemon ativo; não mergeia nem retoma a run. No sync de pilha, o sweep automático não repete a mesma falha para o mesmo par de commits (gate por from_head/to_commit), falhas transitórias usam backoff/limite de network.* e pedidos explícitos reaproveitam a resolução de conflito preservada sem chamar o engine de novo.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":     map[string]any{"type": "string", "description": "ID da run"},
				"confirm":    map[string]any{"type": "boolean", "description": "Confirma a sincronização"},
				"strategy":   map[string]any{"type": "string", "enum": []string{"merge", "rebase"}, "default": "merge", "description": "Estratégia de sincronização"},
				"force":      map[string]any{"type": "boolean", "default": false, "description": "Necessário e válido apenas com strategy=rebase"},
				"budget_usd": map[string]any{"type": "number", "minimum": 0, "default": 0, "description": "Orçamento da resolução automática de conflito; 0 = sem limite"},
			}, "run_id", "confirm"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true},
		},
		map[string]any{
			"name":        "resume",
			"title":       "Retomar",
			"description": "Enfileira resume de uma run ou, com all=true, uma operação resume por run candidata (paused/todo/waiting_network); as filhas rodam em paralelo até control_workers e o resultado do pai lista run_id/status/operation_id em result.runs. Requer daemon ativo.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":     map[string]any{"type": "string", "description": "Run específica"},
				"all":        map[string]any{"type": "boolean", "description": "Retoma todas as runs paused/todo/waiting_network via fan-out de operações resume"},
				"auto":       map[string]any{"type": "boolean", "description": "Aprova gates automaticamente"},
				"budget_usd": map[string]any{"type": "number", "minimum": 0, "description": "Orçamento da execução"},
				"priority":   map[string]any{"type": "integer", "description": "Prioridade da operação resume quando run_id é usado (maior primeiro; default 0; ignorada em all=true)"},
			}),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "approve",
			"title":       "Aprovar gate",
			"description": "Aprova um gate intake, spec, plan ou size.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string"},
				"gate":   map[string]any{"type": "string", "enum": []string{"intake", "spec", "plan", "size"}},
			}, "run_id", "gate"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true},
		},
		map[string]any{
			"name":        "release",
			"title":       "Liberar run",
			"description": "Libera claim e estado de uma run morta. Pede confirmação no OpenCode.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string"},
			}, "run_id"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false},
		},
		map[string]any{
			"name":        "clean_apply",
			"title":       "Aplicar limpeza",
			"description": "Remove worktrees/branches elegíveis. Exige confirm=true e confirmação no OpenCode.",
			"inputSchema": cleanSchema(true),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false},
		},
		map[string]any{
			"name":        "cancel",
			"title":       "Cancelar run",
			"description": "Cancela uma run em andamento ou uma run pausada/needs_input.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string"},
			}, "run_id"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false},
		},
		map[string]any{
			"name":        "refine",
			"title":       "Refinar gate",
			"description": "Refina spec ou plan de uma run pausada, com target explícito. Requer daemon ativo.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":     map[string]any{"type": "string"},
				"target":     map[string]any{"type": "string", "enum": []string{"intake", "spec", "plan"}, "description": "Artefato mais antigo invalidado"},
				"feedback":   map[string]any{"type": "string", "description": "Refinamento humano"},
				"preview_id": map[string]any{"type": "string", "description": "ID retornado por refine_preview"},
				"auto":       map[string]any{"type": "boolean", "description": "Aprova gates automáticos após regenerar"},
				"budget_usd": map[string]any{"type": "number", "minimum": 0},
			}, "run_id", "target", "feedback", "preview_id"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "review_decision",
			"title":       "Aplicar decisão de review externo",
			"description": "Aplica preview confirmado de decisão por item de review externo, emenda spec/plano e retoma a run. Exige preview_id, confirm=true e daemon ativo; nunca chama o modelo para gerar emenda.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":     map[string]any{"type": "string", "description": "ID da run pausada em deliver"},
				"preview_id": map[string]any{"type": "string", "description": "ID retornado por review_decision_preview"},
				"confirm":    map[string]any{"type": "boolean", "description": "Confirmação explícita do apply"},
				"auto":       map[string]any{"type": "boolean", "description": "Aprova gates automáticos na retomada"},
				"budget_usd": map[string]any{"type": "number", "minimum": 0},
			}, "run_id", "preview_id", "confirm"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false},
		},
		map[string]any{
			"name":        "scope_apply",
			"title":       "Aplicar emenda de escopo",
			"description": "Aplica emenda de escopo em run pausada em review, resetando apenas o review. Exige preview_id, confirm=true, confirmação humana explícita, daemon ativo e run pausada em review.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":     map[string]any{"type": "string"},
				"preview_id": map[string]any{"type": "string", "description": "ID retornado por scope_preview"},
				"feedback":   map[string]any{"type": "string", "description": "Justificativa humana da emenda"},
				"paths":      map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string"}, "description": "Arquivos/paths/globs autorizados fora de spec/plano"},
				"confirm":    map[string]any{"type": "boolean", "description": "Confirmação humana explícita da emenda"},
			}, "run_id", "preview_id", "feedback", "paths", "confirm"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "answer",
			"title":       "Responder needs_input",
			"description": "Publica a resposta na fonte e enfileira um rerun no daemon.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string"},
				"text":   map[string]any{"type": "string", "description": "Resposta fornecida pelo humano"},
			}, "run_id", "text"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "create_issue",
			"title":       "Criar issue",
			"description": "Cria uma issue/tarefa na fonte ativa após validar o draft. Campos incompletos exigem allow_incomplete e acknowledged_missing.",
			"inputSchema": issueDraftSchema(true),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "close_issue",
			"title":       "Fechar issue",
			"description": "Fecha uma issue/tarefa na fonte ativa. Se houver run ativa, exige cancel_run=true e só fecha depois do cancelamento confirmado.",
			"inputSchema": objectSchema(map[string]any{
				"issue_id":   map[string]any{"type": "string", "description": "ID da issue/tarefa"},
				"reason":     map[string]any{"type": "string", "description": "Motivo publicado no fechamento"},
				"cancel_run": map[string]any{"type": "boolean", "description": "Cancela a run ativa antes; o fechamento só ocorre após confirmação"},
			}, "issue_id", "reason"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false},
		},
		map[string]any{
			"name":        "approve_issue",
			"title":       "Aprovar coleta de issue",
			"description": "Aprova manualmente a coleta de uma issue adicionando o label de aprovação (aiw:approved) e os labels base na fonte ativa. Exige confirm=true. O próximo ciclo de coleta passa a processar a issue; a política deny não é sobrescrita.",
			"inputSchema": objectSchema(map[string]any{
				"issue_id": map[string]any{"type": "string", "description": "ID da issue/tarefa"},
				"confirm":  map[string]any{"type": "boolean", "description": "Confirmação explícita da aprovação"},
			}, "issue_id", "confirm"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true},
		},
		map[string]any{
			"name":        "hold",
			"title":       "Colocar issue em hold",
			"description": "Adiciona aiw:hold à issue/tarefa na fonte ativa; o daemon deixa de coletá-la.",
			"inputSchema": objectSchema(map[string]any{
				"issue_id": map[string]any{"type": "string"},
			}, "issue_id"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true},
		},
		map[string]any{
			"name":        "unhold",
			"title":       "Remover hold da issue",
			"description": "Remove aiw:hold da issue/tarefa na fonte ativa, permitindo que o daemon a colete.",
			"inputSchema": objectSchema(map[string]any{
				"issue_id": map[string]any{"type": "string"},
			}, "issue_id"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true},
		},
		map[string]any{
			"name":        "set_dependencies",
			"title":       "Definir dependências da issue",
			"description": "Substitui as dependências da issue/tarefa na fonte ativa. Uma lista vazia remove todas. O estado local (depends_on, blocked_by e status) é atualizado imediatamente e de forma atômica.",
			"inputSchema": objectSchema(map[string]any{
				"issue_id":   map[string]any{"type": "string", "description": "ID da issue/tarefa"},
				"depends_on": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "IDs das dependências na mesma fonte"},
			}, "issue_id", "depends_on"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true},
		},
		map[string]any{
			"name":        "ignore_visual_reference",
			"title":       "Ignorar referência visual",
			"description": "Registra que uma task bloqueada no gate de anexos não tem referência visual obrigatória, grava um marcador auditável e enfileira o rerun. Use apenas após confirmar que o texto é terminologia de teste ou que a imagem não se aplica.",
			"inputSchema": objectSchema(map[string]any{
				"run_id": map[string]any{"type": "string", "description": "Run bloqueada em requirements"},
				"reason": map[string]any{"type": "string", "description": "Motivo da dispensa da referência visual"},
			}, "run_id", "reason"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "ci_decision",
			"title":       "Decidir correção de CI",
			"description": "Registra a decisão humana para uma run pausada em delivery e enfileira o resume. Use FIX_CODE, FIX_TEST ou RETRY_CI.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":   map[string]any{"type": "string", "description": "ID da run pausada"},
				"decision": map[string]any{"type": "string", "enum": []string{"FIX_CODE", "FIX_TEST", "RETRY_CI"}, "description": "Decisão humana"},
				"feedback": map[string]any{"type": "string", "description": "Justificativa e instruções para o agente de qualidade"},
			}, "run_id", "decision"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "guide",
			"title":       "Orientar e liberar rodadas",
			"description": "Registra orientação humana em uma run pausada em delivery, libera rodadas de review externo/conflito e enfileira o resume. Exige confirm=true e texto não vazio; rounds opcional > 0.",
			"inputSchema": objectSchema(map[string]any{
				"run_id":   map[string]any{"type": "string", "description": "ID da run pausada em delivery"},
				"feedback": map[string]any{"type": "string", "description": "Texto da orientação humana (não vazio)"},
				"rounds":   map[string]any{"type": "integer", "minimum": 1, "description": "Rodadas liberadas (> 0); default delivery.guided_rounds"},
				"confirm":  map[string]any{"type": "boolean", "description": "Confirmação explícita de liberar rodadas"},
			}, "run_id", "feedback", "confirm"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "operation_cancel",
			"title":       "Cancelar operação",
			"description": "Cancela uma operação assíncrona pendente ou em execução.",
			"inputSchema": objectSchema(map[string]any{
				"operation_id": map[string]any{"type": "string"},
			}, "operation_id"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
		map[string]any{
			"name":        "operation_priority",
			"title":       "Alterar prioridade da operação",
			"description": "Altera a prioridade de uma operação de controle ainda queued. Prioridade maior é atendida primeiro; empates mantêm a ordem FIFO (requested_at, id). Não preempta operação running e não propaga em resume all=true.",
			"inputSchema": objectSchema(map[string]any{
				"operation_id": map[string]any{"type": "string", "description": "ID retornado por resume ou operations"},
				"priority":     map[string]any{"type": "integer", "description": "Prioridade inteira; maior é atendida primeiro; 0 é o default; negativos ficam abaixo do default"},
			}, "operation_id", "priority"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true},
		},
		map[string]any{
			"name":        "config_apply",
			"title":       "Aplicar alteração do config",
			"description": "Aplica um preview do config com lock, backup e auditoria. Exige preview_id, confirm=true e motivo. O restart é separado via daemon_restart.",
			"inputSchema": objectSchema(map[string]any{
				"preview_id": map[string]any{"type": "string", "description": "ID retornado por config_preview"},
				"confirm":    map[string]any{"type": "boolean", "description": "Confirmação explícita do apply"},
				"reason":     map[string]any{"type": "string", "description": "Motivo da alteração"},
			}, "preview_id", "confirm", "reason"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": true, "idempotentHint": false},
		},
		map[string]any{
			"name":        "evidence",
			"title":       "Registrar evidência humana",
			"description": "Registra evidência humana para bloqueios pendentes de review de uma run pausada, sem retomar a execução, sem aprovar bloqueios e sem executar comandos sugeridos. Exige confirmação humana explícita com confirm=true, author, exatamente um entre text e file (texto inline ou arquivo legível) e pelo menos um blocker (ID estável, índice 1-based ou texto).",
			"inputSchema": objectSchema(map[string]any{
				"run_id":   map[string]any{"type": "string", "description": "ID da run pausada com pendência humana"},
				"blockers": map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string"}, "description": "IDs estáveis (b1), índices 1-based ou textos dos bloqueios"},
				"text":     map[string]any{"type": "string", "description": "Conteúdo inline da evidência"},
				"file":     map[string]any{"type": "string", "description": "Caminho de arquivo regular legível com o conteúdo"},
				"author":   map[string]any{"type": "string", "description": "Quem confirmou/forneceu a evidência"},
				"confirm":  map[string]any{"type": "boolean", "description": "Confirmação humana explícita (deve ser true)"},
			}, "run_id", "blockers", "author", "confirm"),
			"annotations": map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false},
		},
	)
}

func issueDraftSchema(create bool) map[string]any {
	if create {
		return objectSchema(map[string]any{
			"preview_id":           map[string]any{"type": "string", "description": "ID retornado por prepare_issue"},
			"allow_incomplete":     map[string]any{"type": "boolean", "description": "Permite criar com campos faltantes de propósito"},
			"acknowledged_missing": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Lista exata de campos faltantes confirmados"},
		}, "preview_id")
	}
	return objectSchema(map[string]any{
		"title":                  map[string]any{"type": "string", "description": "Título da issue"},
		"description":            map[string]any{"type": "string", "description": "Contexto e objetivo"},
		"acceptance":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Critérios de aceite verificáveis"},
		"depends_on":             map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "IDs de tarefas que precisam estar concluídas antes desta"},
		"labels":                 map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"priority":               map[string]any{"type": "string"},
		"assignee":               map[string]any{"type": "string"},
		"repo":                   map[string]any{"type": "string", "description": "Repositório local/hint; default da source/workspace"},
		"attachments":            map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Caminhos locais de imagens; exigem autorização explícita"},
		"attachments_authorized": map[string]any{"type": "boolean", "description": "Confirma que o humano autorizou explicitamente os paths"},
	}, "title")
}

func cleanSchema(apply bool) map[string]any {
	properties := map[string]any{
		"force":           map[string]any{"type": "boolean", "description": "Remove worktrees sujos e branches não merged"},
		"keep_branches":   map[string]any{"type": "boolean", "description": "Preserva branches"},
		"skip_superseded": map[string]any{"type": "boolean", "description": "Não limpa runs superadas"},
		"status":          map[string]any{"type": "string", "description": "Status terminais separados por vírgula"},
	}
	required := []string{}
	if apply {
		properties["confirm"] = map[string]any{"type": "boolean", "description": "Confirma a remoção real"}
		required = append(required, "confirm")
	}
	return objectSchema(properties, required...)
}

func objectSchema(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func (s *Server) callTool(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParams(err)
	}
	if !s.allowWrite && writeTool(params.Name) {
		return nil, &rpcError{Code: -32602, Message: "escrita desabilitada; use aiw mcp --allow-write", Data: params.Name}
	}
	switch params.Name {
	case "situation":
		return s.toolSituation()
	case "status":
		return s.toolStatus(ctx)
	case "report":
		return s.toolReport(ctx, params.Arguments)
	case "ci_status":
		return s.toolCIStatus(params.Arguments)
	case "ci_log":
		return s.toolCILog(ctx, params.Arguments)
	case "ci_decision":
		return s.toolCIDecision(params.Arguments)
	case "guide":
		return s.toolGuide(params.Arguments)
	case "runs":
		return s.toolRuns(ctx, params.Arguments)
	case "run_show":
		return s.toolRunShow(ctx, params.Arguments)
	case "events":
		return s.toolEvents(ctx, params.Arguments)
	case "daemon_status":
		return s.toolDaemonStatus()
	case "update_status":
		return s.toolUpdateStatus()
	case "daemon_start":
		return s.toolDaemonStart(params.Arguments)
	case "daemon_restart":
		return s.toolDaemonRestart(params.Arguments)
	case "daemon_stop":
		return s.toolDaemonStop(params.Arguments)
	case "questions":
		return s.toolQuestions(params.Arguments)
	case "diff":
		return s.toolDiff(params.Arguments)
	case "operations":
		return s.toolOperations(params.Arguments)
	case "operation_show":
		return s.toolOperationShow(params.Arguments)
	case "clean_preview":
		return s.toolClean(ctx, params.Arguments, false)
	case "sources":
		return s.toolSources()
	case "prepare_issue":
		return s.toolPrepareIssue(ctx, params.Arguments)
	case "pause":
		return s.toolPause(params.Arguments)
	case "unpause":
		return s.toolUnpause()
	case "merge":
		return s.toolMerge(params.Arguments)
	case "sync_branch":
		return s.toolSyncBranch(ctx, params.Arguments)
	case "cancel":
		return s.toolCancel(ctx, params.Arguments)
	case "resume":
		return s.toolResume(params.Arguments)
	case "approve":
		return s.toolApprove(params.Arguments)
	case "answer":
		return s.toolAnswer(ctx, params.Arguments)
	case "refine_preview":
		return s.toolRefinePreview(params.Arguments)
	case "refine":
		return s.toolRefine(params.Arguments)
	case "review_decision_preview":
		return s.toolReviewDecisionPreview(ctx, params.Arguments)
	case "review_decision":
		return s.toolReviewDecision(ctx, params.Arguments)
	case "scope_preview":
		return s.toolScopePreview(params.Arguments)
	case "scope_apply":
		return s.toolScopeApply(params.Arguments)
	case "create_issue":
		return s.toolCreateIssue(ctx, params.Arguments)
	case "close_issue":
		return s.toolCloseIssue(ctx, params.Arguments)
	case "approve_issue":
		return s.toolApproveIssue(ctx, params.Arguments)
	case "hold":
		return s.toolHold(ctx, params.Arguments, true)
	case "unhold":
		return s.toolHold(ctx, params.Arguments, false)
	case "set_dependencies":
		return s.toolSetDependencies(ctx, params.Arguments)
	case "ignore_visual_reference":
		return s.toolIgnoreVisualReference(ctx, params.Arguments)
	case "release":
		return s.toolRelease(ctx, params.Arguments)
	case "clean_apply":
		return s.toolClean(ctx, params.Arguments, true)
	case "operation_cancel":
		return s.toolOperationCancel(params.Arguments)
	case "operation_priority":
		return s.toolOperationPriority(params.Arguments)
	case "config_get":
		return s.toolConfigGet()
	case "config_preview":
		return s.toolConfigPreview(params.Arguments)
	case "config_apply":
		return s.toolConfigApply(params.Arguments)
	case "evidence":
		return s.toolEvidence(params.Arguments)
	default:
		return nil, &rpcError{Code: -32602, Message: "unknown tool", Data: params.Name}
	}
}

func writeTool(name string) bool {
	switch name {
	case "pause", "unpause", "merge", "sync_branch", "daemon_start", "daemon_restart", "daemon_stop", "resume", "approve", "release", "clean_apply", "operation_cancel", "operation_priority", "cancel", "answer", "refine", "scope_apply", "review_decision", "create_issue", "close_issue", "approve_issue", "hold", "unhold", "set_dependencies", "ignore_visual_reference", "ci_decision", "guide", "config_apply", "evidence":
		return true
	default:
		return false
	}
}

func (s *Server) toolHold(ctx context.Context, raw json.RawMessage, hold bool) (any, *rpcError) {
	var args struct {
		IssueID string `json:"issue_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if strings.TrimSpace(args.IssueID) == "" {
		return nil, invalidParams(errors.New("issue_id vazio"))
	}
	sourceName := s.activeSourceName()
	src, err := sources.NewRegistry(s.cfg).Open(sourceName)
	if err != nil {
		return toolError(err.Error()), nil
	}
	labeler, ok := src.(source.Labeler)
	if !ok {
		return toolError(fmt.Sprintf("fonte %s não suporta labels", sourceName)), nil
	}
	ref := source.Ref{Source: sourceName, ID: strings.TrimSpace(args.IssueID)}
	if hold {
		err = labeler.AddLabels(ctx, ref, []string{source.HoldLabel})
	} else {
		err = labeler.RemoveLabels(ctx, ref, []string{source.HoldLabel})
	}
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(map[string]any{
		"issue_id": ref.ID,
		"source":   sourceName,
		"label":    source.HoldLabel,
		"held":     hold,
	})
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolApproveIssue(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		IssueID string `json:"issue_id"`
		Confirm bool   `json:"confirm"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !args.Confirm {
		return nil, invalidParams(errors.New("approve_issue exige confirm=true"))
	}
	args.IssueID = strings.TrimSpace(args.IssueID)
	if args.IssueID == "" {
		return nil, invalidParams(errors.New("issue_id vazio"))
	}
	sourceName := s.activeSourceName()
	src, err := sources.NewRegistry(s.cfg).Open(sourceName)
	if err != nil {
		return toolError(err.Error()), nil
	}
	labeler, ok := src.(source.Labeler)
	if !ok {
		return toolError(fmt.Sprintf("fonte %s não suporta labels", sourceName)), nil
	}
	labels, err := approvalLabels(s.cfg, sourceName)
	if err != nil {
		return toolError(err.Error()), nil
	}
	ref := source.Ref{Source: sourceName, ID: args.IssueID}
	if err := labeler.AddLabels(ctx, ref, labels); err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(map[string]any{
		"issue_id": ref.ID,
		"source":   sourceName,
		"labels":   labels,
	})
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func approvalLabels(cfg *config.Config, sourceName string) ([]string, error) {
	sc, err := cfg.SourceConfig(sourceName)
	if err != nil {
		return nil, err
	}
	labels := make([]string, 0, len(sc.Labels)+1)
	seen := map[string]bool{}
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		key := strings.ToLower(value)
		if seen[key] {
			return
		}
		seen[key] = true
		labels = append(labels, value)
	}
	approval := "aiw:approved"
	if sc.Collection != nil && strings.TrimSpace(sc.Collection.ApprovalLabel) != "" {
		approval = strings.TrimSpace(sc.Collection.ApprovalLabel)
	}
	add(approval)
	for _, label := range sc.Labels {
		add(label)
	}
	return labels, nil
}

func (s *Server) toolSetDependencies(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		IssueID   string   `json:"issue_id"`
		DependsOn []string `json:"depends_on"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	args.IssueID = strings.TrimSpace(args.IssueID)
	if args.IssueID == "" {
		return nil, invalidParams(errors.New("issue_id vazio"))
	}
	sourceName := s.activeSourceName()
	src, err := sources.NewRegistry(s.cfg).Open(sourceName)
	if err != nil {
		return toolError(err.Error()), nil
	}
	editor, ok := src.(source.DependencyEditor)
	if !ok {
		return toolError(fmt.Sprintf("fonte %s não suporta dependências", sourceName)), nil
	}
	deps := source.NormalizeDependencies(args.DependsOn)
	ref := source.Ref{Source: sourceName, ID: args.IssueID}
	if err := editor.SetDependencies(ctx, ref, deps); err != nil {
		return toolError(err.Error()), nil
	}
	if sourceName == "" {
		sourceName = src.Name()
	}
	record, stateUpdated, err := s.syncDependencies(ctx, src, sourceName, ref.ID, deps)
	if err != nil {
		return toolError(err.Error()), nil
	}
	blockedBy := record.BlockedBy
	if blockedBy == nil {
		blockedBy = []string{}
	}
	dependsOn := record.DependsOn
	if dependsOn == nil {
		dependsOn = []string{}
	}
	blocked := record.Status == "blocked" ||
		(record.Status == "paused" && (len(record.BlockedBy) > 0 || strings.TrimSpace(record.BlockedReason) != ""))
	value, err := toolResult(map[string]any{
		"issue_id":      ref.ID,
		"source":        sourceName,
		"depends_on":    dependsOn,
		"blocked":       blocked,
		"blocked_by":    blockedBy,
		"reason":        record.BlockedReason,
		"state_updated": stateUpdated,
	})
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolIgnoreVisualReference(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID  string `json:"run_id"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	result, err := control.IgnoreVisualReference(ctx, s.cfg, args.RunID, args.Reason)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) activeSourceName() string {
	name := s.cfg.DefaultSource
	if info, active := control.DaemonActive(s.cfg, 15*time.Second); active && strings.TrimSpace(info.Source) != "" {
		name = info.Source
	}
	return name
}

func (s *Server) toolSources() (any, *rpcError) {
	registry := sources.NewRegistry(s.cfg)
	info, active := control.DaemonActive(s.cfg, 15*time.Second)
	activeSource := s.cfg.DefaultSource
	if active && strings.TrimSpace(info.Source) != "" {
		activeSource = info.Source
	}
	names := make([]string, 0, len(s.cfg.Sources))
	for name := range s.cfg.Sources {
		names = append(names, name)
	}
	sort.Strings(names)
	items := make([]map[string]any, 0, len(names))
	for _, name := range names {
		sc := s.cfg.Sources[name]
		item := map[string]any{"name": name, "driver": sc.Driver, "default": name == s.cfg.DefaultSource, "active": name == activeSource, "labels": sc.Labels, "repo_path": sc.RepoPath}
		src, err := registry.Open(name)
		if err != nil {
			item["error"] = err.Error()
			items = append(items, item)
			continue
		}
		_, canCreate := src.(source.TaskCreator)
		item["can_create"] = canCreate
		item["caps"] = src.Caps()
		items = append(items, item)
	}
	value, err := toolResult(map[string]any{
		"active_source": activeSource,
		"daemon_active": active,
		"sources":       items,
	})
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolPrepareIssue(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var draft source.TaskDraft
	if err := json.Unmarshal(raw, &draft); err != nil {
		return nil, invalidParams(err)
	}
	preview, err := taskcreate.New(s.cfg).Prepare(ctx, draft)
	if err != nil {
		return toolError(err.Error()), nil
	}
	s.rememberIssuePreview(preview)
	value, err := toolResult(preview)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolCreateIssue(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		PreviewID           string   `json:"preview_id"`
		AllowIncomplete     bool     `json:"allow_incomplete"`
		AcknowledgedMissing []string `json:"acknowledged_missing"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	preview, err := s.loadIssuePreview(args.PreviewID)
	if err != nil {
		return toolError(err.Error()), nil
	}
	result, err := taskcreate.New(s.cfg).Create(ctx, taskcreate.Request{
		Draft:               preview.Draft,
		PreviewID:           preview.PreviewID,
		AllowIncomplete:     args.AllowIncomplete,
		AcknowledgedMissing: args.AcknowledgedMissing,
	})
	if err != nil {
		return toolError(err.Error()), nil
	}
	s.forgetIssuePreview(args.PreviewID)
	value, err := toolResult(result)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) rememberIssuePreview(preview *taskcreate.Preview) {
	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	if s.previews == nil {
		s.previews = map[string]cachedIssuePreview{}
	}
	now := time.Now().UTC()
	for id, cached := range s.previews {
		if now.Sub(cached.createdAt) > time.Hour {
			delete(s.previews, id)
		}
	}
	s.previews[preview.PreviewID] = cachedIssuePreview{preview: *preview, createdAt: now}
}

func (s *Server) loadIssuePreview(id string) (*taskcreate.Preview, error) {
	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	id = strings.TrimSpace(id)
	cached, ok := s.previews[id]
	if !ok || id == "" {
		return nil, errors.New("preview expirado ou inválido; gere um novo preview")
	}
	if time.Since(cached.createdAt) > time.Hour {
		delete(s.previews, id)
		return nil, errors.New("preview expirado ou inválido; gere um novo preview")
	}
	preview := cached.preview
	return &preview, nil
}

func (s *Server) forgetIssuePreview(id string) {
	s.previewMu.Lock()
	defer s.previewMu.Unlock()
	delete(s.previews, id)
}

func (s *Server) toolCloseIssue(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		IssueID   string `json:"issue_id"`
		Reason    string `json:"reason"`
		CancelRun bool   `json:"cancel_run"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	result, err := control.CloseIssue(ctx, s.cfg, s.store, args.IssueID, args.Reason, args.CancelRun)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolDaemonStart(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		Confirm         bool    `json:"confirm"`
		Workers         int     `json:"workers"`
		ControlWorkers  int     `json:"control_workers"`
		IntervalSeconds int     `json:"interval_seconds"`
		Source          string  `json:"source"`
		Repo            string  `json:"repo"`
		Engine          string  `json:"engine"`
		BudgetUSD       float64 `json:"budget_usd"`
		MaxTasks        int     `json:"max_tasks"`
		Auto            bool    `json:"auto"`
		NoWriteBack     bool    `json:"no_write_back"`
		Force           bool    `json:"force"`
		StatusAddr      string  `json:"status_addr"`
		WebhookAddr     string  `json:"webhook_addr"`
		TimeoutSeconds  int     `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !args.Confirm {
		return toolError("start exige confirm=true"), nil
	}
	interval := time.Duration(args.IntervalSeconds) * time.Second
	if args.IntervalSeconds <= 0 {
		interval = time.Minute
	}
	timeout := time.Duration(args.TimeoutSeconds) * time.Second
	if args.TimeoutSeconds <= 0 {
		timeout = daemonstart.DefaultTimeout
	}
	result, err := daemonstart.Start(context.Background(), s.cfg, daemonstart.Options{
		Workers:        args.Workers,
		ControlWorkers: args.ControlWorkers,
		Interval:       interval,
		Source:         args.Source,
		Repo:           args.Repo,
		Engine:         args.Engine,
		BudgetUSD:      args.BudgetUSD,
		MaxTasks:       args.MaxTasks,
		AutoApprove:    args.Auto,
		NoWriteBack:    args.NoWriteBack,
		Force:          args.Force,
		StatusAddr:     args.StatusAddr,
		WebhookAddr:    args.WebhookAddr,
		Timeout:        timeout,
	})
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolDaemonStatus() (any, *rpcError) {
	info, active := control.DaemonActive(s.cfg, 15*time.Second)
	value := map[string]any{"active": active}
	if info.PID != 0 {
		value["daemon"] = info
	}
	if restart, ok := daemonrestart.Latest(s.cfg); ok {
		value["restart"] = restart
	}
	value["draining"] = draining.Active(s.cfg.DataDir())
	if state, ok := draining.Read(s.cfg.DataDir()); ok {
		value["drain"] = state
	}
	if warnings := mergeConfigWarnings(s.cfg.Warnings, info.ConfigWarnings); len(warnings) > 0 {
		value["config_warnings"] = warnings
	}
	value["update"] = s.probeUpdate(info, active)
	result, err := toolResult(value)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

func (s *Server) toolUpdateStatus() (any, *rpcError) {
	info, active := control.DaemonActive(s.cfg, 15*time.Second)
	value, err := toolResult(s.probeUpdate(info, active))
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

type daemonRestartArgs struct {
	Confirm         bool    `json:"confirm"`
	Cancel          bool    `json:"cancel"`
	Workers         int     `json:"workers"`
	IntervalSeconds int     `json:"interval_seconds"`
	Engine          string  `json:"engine"`
	BudgetUSD       float64 `json:"budget_usd"`
	MaxTasks        int     `json:"max_tasks"`
	Source          string  `json:"source"`
	Force           bool    `json:"force"`
	TimeoutSeconds  int     `json:"timeout_seconds"`
}

// buildDaemonRestartArgv monta o comando do restart. Sem timeout_seconds
// explícito, --timeout é omitido para o CLI resolver defaults.drain_timeout.
func buildDaemonRestartArgv(cfg *config.Config, id string, args daemonRestartArgs) []string {
	argv := []string{"--root", cfg.Root}
	if cfg.Path != "" {
		argv = append(argv, "--config", cfg.Path)
	}
	argv = append(argv, "daemon", "restart", "--request", id)
	if args.TimeoutSeconds > 0 {
		argv = append(argv, "--timeout", (time.Duration(args.TimeoutSeconds) * time.Second).String())
	}
	if args.Workers > 0 {
		argv = append(argv, "--workers", strconv.Itoa(args.Workers))
	}
	if args.IntervalSeconds > 0 {
		argv = append(argv, "--interval", (time.Duration(args.IntervalSeconds) * time.Second).String())
	}
	if strings.TrimSpace(args.Source) != "" {
		argv = append(argv, "--source", args.Source)
	}
	if strings.TrimSpace(args.Engine) != "" {
		argv = append(argv, "--engine", args.Engine)
	}
	if args.BudgetUSD > 0 {
		argv = append(argv, "--budget", strconv.FormatFloat(args.BudgetUSD, 'f', -1, 64))
	}
	if args.MaxTasks > 0 {
		argv = append(argv, "--max-tasks", strconv.Itoa(args.MaxTasks))
	}
	if args.Force {
		argv = append(argv, "--force")
	}
	return argv
}

func daemonRestartCancelConflict(raw json.RawMessage) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return ""
	}
	conflicts := []struct {
		key  string
		flag string
	}{
		{"force", "--force"},
		{"timeout_seconds", "--timeout"},
		{"workers", "--workers"},
		{"interval_seconds", "--interval"},
		{"source", "--source"},
		{"engine", "--engine"},
		{"budget_usd", "--budget"},
		{"max_tasks", "--max-tasks"},
	}
	for _, conflict := range conflicts {
		if _, ok := fields[conflict.key]; ok {
			return conflict.flag
		}
	}
	return ""
}

func (s *Server) toolDaemonRestart(raw json.RawMessage) (any, *rpcError) {
	var args daemonRestartArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !args.Confirm {
		return toolError("restart exige confirm=true"), nil
	}
	if args.Cancel {
		if flag := daemonRestartCancelConflict(raw); flag != "" {
			return toolError(fmt.Sprintf("--cancel não pode ser combinado com %s", flag)), nil
		}
		result, err := daemonrestart.Cancel(context.Background(), s.cfg, daemonrestart.CancelOptions{})
		if err != nil {
			return toolError(err.Error()), nil
		}
		payload := map[string]any{
			"request_id":   result.RequestID,
			"restart_id":   result.RequestID,
			"old_pid":      result.OldPID,
			"status":       result.Status,
			"message":      result.Message,
			"resumed_runs": result.ResumedRuns,
		}
		if result.Warning != "" {
			payload["warning"] = result.Warning
		}
		value, err := toolResult(payload)
		if err != nil {
			return nil, invalidParams(err)
		}
		return value, nil
	}
	info, active := control.DaemonActive(s.cfg, 15*time.Second)
	if !active {
		return toolError("daemon não está ativo"), nil
	}
	overrides := daemonstart.Options{
		Workers:   args.Workers,
		Interval:  time.Duration(args.IntervalSeconds) * time.Second,
		Engine:    args.Engine,
		BudgetUSD: args.BudgetUSD,
		MaxTasks:  args.MaxTasks,
		Source:    args.Source,
	}
	plan, err := daemonrestart.BuildRestartPlan(s.cfg, info, overrides)
	if err != nil {
		return toolError(err.Error()), nil
	}
	binary, err := os.Executable()
	if err != nil || strings.TrimSpace(binary) == "" {
		binary = "aiw"
	}
	id := daemonrestart.NewID()
	logPath := daemonrestart.LogPath(s.cfg, id)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return toolError(err.Error()), nil
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return toolError(err.Error()), nil
	}
	defer logFile.Close()
	argv := buildDaemonRestartArgv(s.cfg, id, args)
	cmd := exec.Command(binary, argv...)
	cmd.Dir = s.cfg.Root
	cmd.Env = os.Environ()
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if _, err := process.Start(cmd); err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(map[string]any{
		"restart_id": id,
		"old_pid":    info.PID,
		"old_args":   plan.OldArgs,
		"new_args":   plan.NewArgs,
		"workers":    plan.Workers,
		"log_path":   logPath,
		"state_path": daemonrestart.StatePath(s.cfg, id),
		"status":     "running",
	})
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

type daemonStopArgs struct {
	Confirm        bool `json:"confirm"`
	Force          bool `json:"force"`
	TimeoutSeconds int  `json:"timeout_seconds"`
}

// daemonStopOptions converte os argumentos. timeout_seconds ausente/<= 0 fica
// com Timeout 0 para daemonstop.Stop resolver defaults.drain_timeout/default.
func daemonStopOptions(args daemonStopArgs) daemonstop.Options {
	timeout := time.Duration(args.TimeoutSeconds) * time.Second
	if args.TimeoutSeconds <= 0 {
		timeout = 0
	}
	return daemonstop.Options{Force: args.Force, Timeout: timeout}
}

func (s *Server) toolDaemonStop(raw json.RawMessage) (any, *rpcError) {
	var args daemonStopArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !args.Confirm {
		return toolError("stop exige confirm=true"), nil
	}
	if args.TimeoutSeconds > 3600 {
		return toolError("timeout_seconds inválido"), nil
	}
	result, err := daemonstop.Stop(context.Background(), s.cfg, daemonStopOptions(args))
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolOperations(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		Limit int `json:"limit"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, invalidParams(err)
		}
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	all, err := store.List(0)
	if err != nil {
		return toolError(err.Error()), nil
	}
	total := len(all)
	if len(all) > limit {
		all = all[:limit]
	}
	result, err := toolResult(map[string]any{"total": total, "operations": all})
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

func (s *Server) toolOperationShow(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		OperationID string `json:"operation_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	operation, err := store.Get(args.OperationID)
	if err != nil {
		return toolError(err.Error()), nil
	}
	result, err := toolResult(operation)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

func (s *Server) toolQuestions(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !validRunID(args.RunID) {
		return nil, invalidParams(errors.New("run_id inválido"))
	}
	dir := filepath.Join(s.cfg.RunsDir(), args.RunID)
	value := map[string]any{"run_id": args.RunID}
	found := false
	for _, name := range []string{"questions.md", "assumptions.md", "intake.md", "answer.md"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return toolError(err.Error()), nil
		}
		value[strings.TrimSuffix(name, ".md")] = string(data)
		found = true
	}
	if !found {
		return toolError("nenhum questions.md/intake.md encontrado para a run"), nil
	}
	result, err := toolResult(value)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

func (s *Server) toolDiff(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID    string `json:"run_id"`
		MaxChars int    `json:"max_chars"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !validRunID(args.RunID) {
		return nil, invalidParams(errors.New("run_id inválido"))
	}
	limit := args.MaxChars
	if limit <= 0 {
		limit = 60000
	}
	path := filepath.Join(s.cfg.RunsDir(), args.RunID, "diff.patch")
	data, err := os.ReadFile(path)
	if err != nil {
		return toolError("diff.patch não encontrado: " + err.Error()), nil
	}
	text := string(data)
	truncated := false
	if len(text) > limit {
		text = text[:limit]
		truncated = true
	}
	result, err := toolResult(map[string]any{
		"run_id":    args.RunID,
		"path":      path,
		"diff":      text,
		"truncated": truncated,
	})
	if err != nil {
		return nil, invalidParams(err)
	}
	return result, nil
}

func (s *Server) toolCancel(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	result, err := control.Cancel(ctx, s.cfg, s.store, args.RunID)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolAnswer(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID string `json:"run_id"`
		Text  string `json:"text"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	result, err := control.Answer(ctx, s.cfg, args.RunID, args.Text)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolEvidence(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID    string   `json:"run_id"`
		Blockers []string `json:"blockers"`
		Text     string   `json:"text"`
		File     string   `json:"file"`
		Author   string   `json:"author"`
		Confirm  bool     `json:"confirm"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !args.Confirm {
		return toolError("evidence exige confirm=true"), nil
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	if strings.TrimSpace(args.Author) == "" {
		return nil, invalidParams(errors.New("author obrigatório"))
	}
	blockers := make([]string, 0, len(args.Blockers))
	for _, blocker := range args.Blockers {
		if trimmed := strings.TrimSpace(blocker); trimmed != "" {
			blockers = append(blockers, trimmed)
		}
	}
	if len(blockers) == 0 {
		return nil, invalidParams(errors.New("blockers não vazio é obrigatório"))
	}
	hasText := strings.TrimSpace(args.Text) != ""
	hasFile := strings.TrimSpace(args.File) != ""
	if hasText == hasFile {
		return nil, invalidParams(errors.New("informe exatamente um entre text e file"))
	}
	result, err := control.RecordEvidence(s.cfg, control.EvidenceInput{
		RunID:    args.RunID,
		Blockers: blockers,
		Text:     args.Text,
		FilePath: args.File,
		Author:   args.Author,
	})
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolRefinePreview(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID    string `json:"run_id"`
		Target   string `json:"target"`
		Feedback string `json:"feedback"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	target := strings.ToLower(strings.TrimSpace(args.Target))
	if target != control.TargetIntake && target != control.TargetSpec && target != control.TargetPlan {
		return nil, invalidParams(errors.New("target inválido (use intake, spec ou plan)"))
	}
	if strings.TrimSpace(args.Feedback) == "" {
		return nil, invalidParams(errors.New("feedback vazio"))
	}
	preview, err := control.PreviewRefine(s.cfg, args.RunID, target, args.Feedback)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(preview)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolRefine(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID     string  `json:"run_id"`
		Target    string  `json:"target"`
		Feedback  string  `json:"feedback"`
		PreviewID string  `json:"preview_id"`
		Auto      bool    `json:"auto"`
		BudgetUSD float64 `json:"budget_usd"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	target := strings.ToLower(strings.TrimSpace(args.Target))
	if target != control.TargetIntake && target != control.TargetSpec && target != control.TargetPlan {
		return nil, invalidParams(errors.New("target inválido (use intake, spec ou plan)"))
	}
	if strings.TrimSpace(args.Feedback) == "" {
		return nil, invalidParams(errors.New("feedback vazio"))
	}
	if _, err := control.ValidateRefinePreview(s.cfg, args.RunID, target, args.Feedback, args.PreviewID); err != nil {
		return toolError(err.Error()), nil
	}
	if _, active := control.DaemonActive(s.cfg, 15*time.Second); !active {
		return toolError("daemon não está ativo; inicie aiw daemon para processar refinamentos"), nil
	}
	ops, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	operation, ok, err := ops.EnqueueIfIdle(control.ActionRefine, args.RunID, map[string]any{
		"target":     target,
		"feedback":   args.Feedback,
		"preview_id": strings.TrimSpace(args.PreviewID),
		"auto":       args.Auto,
		"budget_usd": args.BudgetUSD,
	}, nil)
	if err != nil {
		return toolError(err.Error()), nil
	}
	if !ok {
		return toolError(busyRunMessage(args.RunID)), nil
	}
	value, err := toolResult(map[string]any{"operation": operation})
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolReviewDecisionPreview(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID     string                        `json:"run_id"`
		Decisions []control.ReviewDecisionInput `json:"decisions"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	if len(args.Decisions) == 0 {
		return nil, invalidParams(errors.New("informe ao menos uma decisão"))
	}
	preview, err := control.PreviewReviewDecision(ctx, s.cfg, nil, args.RunID, args.Decisions, "coordinator")
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(preview)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolReviewDecision(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID     string  `json:"run_id"`
		PreviewID string  `json:"preview_id"`
		Confirm   bool    `json:"confirm"`
		Auto      bool    `json:"auto"`
		BudgetUSD float64 `json:"budget_usd"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	if strings.TrimSpace(args.PreviewID) == "" {
		return nil, invalidParams(errors.New("preview_id obrigatório"))
	}
	if !args.Confirm {
		return toolError("review_decision exige confirm=true"), nil
	}
	operation, err := control.EnqueueReviewDecision(ctx, s.cfg, nil, args.RunID, args.PreviewID, args.Confirm, args.Auto, args.BudgetUSD)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(map[string]any{"operation": operation})
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolScopePreview(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID    string   `json:"run_id"`
		Feedback string   `json:"feedback"`
		Paths    []string `json:"paths"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	if strings.TrimSpace(args.Feedback) == "" {
		return nil, invalidParams(errors.New("feedback vazio"))
	}
	if len(args.Paths) == 0 {
		return nil, invalidParams(errors.New("paths vazio"))
	}
	preview, err := control.PreviewScopeAmend(s.cfg, args.RunID, args.Feedback, args.Paths)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(preview)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolScopeApply(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID     string   `json:"run_id"`
		PreviewID string   `json:"preview_id"`
		Feedback  string   `json:"feedback"`
		Paths     []string `json:"paths"`
		Confirm   bool     `json:"confirm"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !args.Confirm {
		return toolError("scope_apply exige confirm=true"), nil
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	if strings.TrimSpace(args.Feedback) == "" {
		return nil, invalidParams(errors.New("feedback vazio"))
	}
	if len(args.Paths) == 0 {
		return nil, invalidParams(errors.New("paths vazio"))
	}
	if strings.TrimSpace(args.PreviewID) == "" {
		return toolError("preview_id obrigatório; chame aiw_scope_preview antes de aplicar a emenda"), nil
	}
	if _, err := control.ValidateScopeAmendPreview(s.cfg, args.RunID, args.Feedback, args.Paths, args.PreviewID); err != nil {
		return toolError(err.Error()), nil
	}
	if _, active := control.DaemonActive(s.cfg, 15*time.Second); !active {
		return toolError("daemon não está ativo; inicie aiw daemon para processar a emenda de escopo"), nil
	}
	ops, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	operation, ok, err := ops.EnqueueIfIdle(control.ActionScopeAmend, args.RunID, map[string]any{
		"preview_id": strings.TrimSpace(args.PreviewID),
		"feedback":   args.Feedback,
		"paths":      args.Paths,
	}, nil)
	if err != nil {
		return toolError(err.Error()), nil
	}
	if !ok {
		return toolError(busyRunMessage(args.RunID)), nil
	}
	value, err := toolResult(map[string]any{"operation": operation})
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolPause(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID  string `json:"run_id"`
		Reason string `json:"reason"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, invalidParams(err)
		}
	}
	if args.RunID != "" {
		if err := control.ValidateRunID(args.RunID); err != nil {
			return nil, invalidParams(err)
		}
	}
	result, err := control.Pause(s.cfg, args.RunID, args.Reason)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolUnpause() (any, *rpcError) {
	result, err := control.Unpause(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolMerge(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID string `json:"run_id"`
		PRURL string `json:"pr_url"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	info, active := control.DaemonActive(s.cfg, 15*time.Second)
	if !active {
		return toolError("daemon não está ativo; inicie aiw daemon para processar o merge"), nil
	}
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	operation, ok, err := store.EnqueueIfIdle(control.ActionMerge, args.RunID, map[string]any{"pr_url": args.PRURL}, nil)
	if err != nil {
		return toolError(err.Error()), nil
	}
	if !ok {
		return toolError(busyRunMessage(args.RunID)), nil
	}
	value, err := toolResult(map[string]any{"operation": operation, "daemon": info})
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolSyncBranch(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID     string  `json:"run_id"`
		Confirm   bool    `json:"confirm"`
		Strategy  string  `json:"strategy"`
		Force     bool    `json:"force"`
		BudgetUSD float64 `json:"budget_usd"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !args.Confirm {
		return toolError("sync_branch exige confirm=true"), nil
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	strategy, err := pipeline.NormalizeSyncBranchStrategy(args.Strategy)
	if err != nil {
		return nil, invalidParams(errors.New("strategy inválido (use merge ou rebase)"))
	}
	if err := pipeline.ValidateSyncBranchOptions(strategy, args.Force); err != nil {
		return nil, invalidParams(err)
	}
	info, active := control.DaemonActive(s.cfg, 15*time.Second)
	if !active {
		return toolError("daemon não está ativo; inicie aiw daemon para processar o sync_branch"), nil
	}
	if main, err := worktree.CanonicalProjectRoot(ctx, s.cfg.Root); err == nil && main != "" && main != s.cfg.Root {
		return toolError(fmt.Sprintf("root %s é uma worktree AIW; use o repositório principal %s", s.cfg.Root, main)), nil
	}
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	operation, ok, err := store.EnqueueIfIdle(control.ActionSyncBranch, args.RunID, map[string]any{
		"strategy":   string(strategy),
		"force":      args.Force,
		"budget_usd": args.BudgetUSD,
	}, nil)
	if err != nil {
		return toolError(err.Error()), nil
	}
	if !ok {
		return toolError(busyRunMessage(args.RunID)), nil
	}
	value, err := toolResult(map[string]any{"operation": operation, "daemon": info})
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolResume(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID     string  `json:"run_id"`
		All       bool    `json:"all"`
		Auto      bool    `json:"auto"`
		BudgetUSD float64 `json:"budget_usd"`
		Priority  int     `json:"priority"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, invalidParams(err)
		}
	}
	if args.All == (args.RunID != "") {
		return nil, invalidParams(errors.New("use run_id ou all=true, não ambos"))
	}
	if args.RunID != "" {
		if err := control.ValidateRunID(args.RunID); err != nil {
			return nil, invalidParams(err)
		}
	}
	info, active := control.DaemonActive(s.cfg, 15*time.Second)
	if !active {
		return toolError("daemon não está ativo; inicie aiw daemon para processar operações assíncronas"), nil
	}
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	action := control.ActionResume
	if args.All {
		action = control.ActionResumeAll
	}
	var operation *control.Operation
	if action == control.ActionResume {
		enqueuedOp, ok, err := store.EnqueueIfIdle(action, args.RunID, map[string]any{
			"auto":       args.Auto,
			"budget_usd": args.BudgetUSD,
		}, nil, args.Priority)
		if err != nil {
			return toolError(err.Error()), nil
		}
		if !ok {
			return toolError(busyRunMessage(args.RunID)), nil
		}
		operation = enqueuedOp
	} else {
		enqueuedOp, err := store.Enqueue(action, args.RunID, map[string]any{
			"auto":       args.Auto,
			"budget_usd": args.BudgetUSD,
		})
		if err != nil {
			return toolError(err.Error()), nil
		}
		operation = enqueuedOp
	}
	value, err := toolResult(map[string]any{"operation": operation, "daemon": info})
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolApprove(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID string `json:"run_id"`
		Gate  string `json:"gate"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	run, err := control.Approve(s.cfg, args.RunID, args.Gate)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(map[string]any{"run_id": run.ID, "gate": args.Gate, "gates": run.Gates})
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolRelease(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	result, err := control.Release(ctx, s.cfg, s.store, args.RunID)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolClean(ctx context.Context, raw json.RawMessage, apply bool) (any, *rpcError) {
	var args struct {
		Force          bool   `json:"force"`
		KeepBranches   bool   `json:"keep_branches"`
		SkipSuperseded bool   `json:"skip_superseded"`
		Status         string `json:"status"`
		Confirm        bool   `json:"confirm"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, invalidParams(err)
		}
	}
	if apply && !args.Confirm {
		return nil, invalidParams(errors.New("confirm=true obrigatório para clean_apply"))
	}
	statuses, err := clean.ParseStatuses(args.Status)
	if err != nil {
		return nil, invalidParams(err)
	}
	result, err := clean.Run(ctx, s.cfg, s.store, clean.Options{
		Statuses:       statuses,
		DryRun:         !apply,
		Force:          args.Force,
		KeepBranches:   args.KeepBranches,
		SkipSuperseded: args.SkipSuperseded,
	})
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(result)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolOperationCancel(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		OperationID string `json:"operation_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	operation, err := store.Cancel(args.OperationID)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(operation)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

func (s *Server) toolOperationPriority(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		OperationID string `json:"operation_id"`
		Priority    *int   `json:"priority"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if args.Priority == nil {
		return nil, invalidParams(errors.New("priority obrigatório"))
	}
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	operation, err := store.SetPriority(args.OperationID, *args.Priority)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(operation)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return value, nil
}

type statusActiveTask struct {
	report.Task
	ControlQueuedPosition    int    `json:"control_queued_position,omitempty"`
	ControlQueuedAction      string `json:"control_queued_action,omitempty"`
	ControlQueuedOperationID string `json:"control_queued_operation_id,omitempty"`
	ControlQueuedPriority    int    `json:"control_queued_priority,omitempty"`
}

func (s *Server) toolStatus(ctx context.Context) (any, *rpcError) {
	built, err := report.Build(s.cfg, s.store, report.Options{})
	if err != nil {
		return toolError(err.Error()), nil
	}
	queuedControl := s.queuedControlByRun()
	active := make([]statusActiveTask, 0)
	for _, task := range built.Tasks {
		switch task.Status {
		case "running", "queued", "waiting_network", "pr_open", "paused", "needs_approval", "needs_input", "failed", "blocked":
			item := statusActiveTask{Task: task}
			if info, ok := queuedControl[task.RunID]; ok {
				item.ControlQueuedPosition = info.Position
				item.ControlQueuedAction = info.Action
				item.ControlQueuedOperationID = info.OperationID
				item.ControlQueuedPriority = info.Priority
			}
			active = append(active, item)
		}
	}
	operations, activeOps, queuedOps := s.situationOperations()
	controlOperations := make([]map[string]any, 0, len(operations))
	for _, operation := range operations {
		if operation.Status != control.StatusRunning && operation.Status != control.StatusQueued {
			continue
		}
		entry := map[string]any{
			"id":           operation.ID,
			"action":       operation.Action,
			"status":       operation.Status,
			"run_id":       operation.RunID,
			"requested_at": operation.RequestedAt,
			"started_at":   operation.StartedAt,
		}
		if operation.Priority != 0 {
			entry["priority"] = operation.Priority
		}
		controlOperations = append(controlOperations, entry)
	}
	daemonInfo, daemonActive := control.DaemonActive(s.cfg, 15*time.Second)
	if !daemonActive {
		daemonInfo, _ = control.ReadDaemonInfo(s.cfg)
	}
	result, err := toolResult(map[string]any{
		"generated_at":       built.GeneratedAt,
		"root":               built.Root,
		"paused":             built.Paused,
		"control":            s.controlSnapshot(built.Paused),
		"summary":            built.Summary,
		"active":             active,
		"claims":             built.Claims,
		"alerts":             built.Alerts,
		"control_operations": controlOperations,
		"control_summary": map[string]any{
			"active_control_operations": activeOps,
			"queued_control_operations": queuedOps,
			"control_workers":           s.controlWorkers(daemonInfo, daemonActive),
		},
	})
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

func (s *Server) toolReport(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		SummaryOnly bool `json:"summary_only"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, invalidParams(err)
		}
	}
	built, err := report.Build(s.cfg, s.store, report.Options{})
	if err != nil {
		return toolError(err.Error()), nil
	}
	var value any = built
	if args.SummaryOnly {
		value = map[string]any{
			"generated_at": built.GeneratedAt,
			"root":         built.Root,
			"paused":       built.Paused,
			"source":       built.Source,
			"summary":      built.Summary,
			"alerts":       built.Alerts,
		}
	}
	result, err := toolResult(value)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

type runSummary struct {
	RunID         string                      `json:"run_id"`
	Current       bool                        `json:"current"`
	SupersededBy  string                      `json:"superseded_by,omitempty"`
	TaskID        string                      `json:"task_id"`
	Title         string                      `json:"title"`
	Source        string                      `json:"source,omitempty"`
	Status        string                      `json:"status"`
	Stage         string                      `json:"stage,omitempty"`
	Delivery      string                      `json:"delivery,omitempty"`
	DeliveryState *pipeline.DeliveryStateView `json:"delivery_state,omitempty"`
	Repo          string                      `json:"repo,omitempty"`
	Branch        string                      `json:"branch,omitempty"`
	Worktree      string                      `json:"worktree,omitempty"`
	CostUSD       float64                     `json:"cost_usd"`
	InputTokens   int                         `json:"input_tokens"`
	OutputTokens  int                         `json:"output_tokens"`
	CreatedAt     time.Time                   `json:"created_at"`
	UpdatedAt     time.Time                   `json:"updated_at"`
	PRURL         string                      `json:"pr_url,omitempty"`
	Error         string                      `json:"error,omitempty"`
}

func deliveryStatus(run *pipeline.RunState) string {
	if run != nil && run.Delivery != nil {
		return pipeline.NormalizeDeliveryStatus(run)
	}
	return ""
}

func (s *Server) toolRuns(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		Limit  int    `json:"limit"`
		Status string `json:"status"`
		All    bool   `json:"all"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, invalidParams(err)
		}
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	entries, err := runview.Build(s.cfg, s.store)
	if err != nil {
		return toolError(err.Error()), nil
	}
	if !args.All {
		entries = runview.Current(entries)
	}
	filtered := make([]runview.Entry, 0, len(entries))
	for _, entry := range entries {
		if args.Status != "" && entry.Run.Status != args.Status {
			continue
		}
		filtered = append(filtered, entry)
	}
	total := len(filtered)
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	out := make([]runSummary, 0, len(filtered))
	for _, entry := range filtered {
		run := entry.Run
		out = append(out, runSummary{
			RunID:         run.ID,
			Current:       entry.Current,
			SupersededBy:  entry.SupersededBy,
			TaskID:        run.Task.ExternalID,
			Title:         run.Task.Title,
			Source:        run.Source,
			Status:        run.Status,
			Stage:         run.Stage,
			Delivery:      deliveryStatus(run),
			DeliveryState: pipeline.DeriveDeliveryStateView(run),
			Repo:          run.Repo,
			Branch:        run.Branch,
			Worktree:      run.Worktree,
			CostUSD:       run.Usage.CostUSD,
			InputTokens:   run.Usage.InputTokens,
			OutputTokens:  run.Usage.OutputTokens,
			CreatedAt:     run.CreatedAt,
			UpdatedAt:     run.UpdatedAt,
			PRURL:         run.PRURL,
			Error:         run.Error,
		})
	}
	result, err := toolResult(map[string]any{"total": total, "runs": out})
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

func (s *Server) toolRunShow(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID       string `json:"run_id"`
		EventsLimit int    `json:"events_limit"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !validRunID(args.RunID) {
		return nil, invalidParams(errors.New("run_id inválido"))
	}
	run, err := pipeline.LoadRun(s.cfg, args.RunID)
	if err != nil {
		return toolError("run não encontrada: " + err.Error()), nil
	}
	limit := args.EventsLimit
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	events := s.readRunEvents(args.RunID)
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	displayRun := run
	if run.Delivery != nil {
		copyRun := *run
		copyDelivery := *run.Delivery
		copyDelivery.Status = pipeline.NormalizeDeliveryStatus(run)
		copyRun.Delivery = &copyDelivery
		displayRun = &copyRun
	}
	view := runShowView{RunState: displayRun, GuidanceSummary: pipeline.BuildGuidanceSummary(run)}
	payload := map[string]any{
		"run":            view,
		"delivery_state": pipeline.DeriveDeliveryStateView(run),
		"events":         events,
	}
	if run.BranchSync != nil {
		payload["branch_sync"] = run.BranchSync
		if action := pipeline.BranchSyncAction(run.BranchSync); action != "" {
			payload["branch_sync_action"] = action
		}
	}
	var dependsOn []string
	blockedBy := []string{}
	blockedReason := ""
	if record, found := s.store.FindByRunID(run.ID); found {
		dependsOn = append([]string{}, record.DependsOn...)
		blockedBy = append([]string{}, record.BlockedBy...)
		blockedReason = record.BlockedReason
	} else {
		dependsOn = append([]string{}, source.NormalizeDependencies(run.Task.DependsOn)...)
	}
	payload["dependency_state"] = map[string]any{
		"depends_on":     dependsOn,
		"blocked_by":     blockedBy,
		"blocked_reason": blockedReason,
		"blocked":        len(blockedBy) > 0 || blockedReason != "",
	}
	result, err := toolResult(payload)
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

// runShowView preserva todos os campos da run e acrescenta o resumo derivado
// da orientação humana apenas na serialização de run_show, sem persistir no
// run.json.
type runShowView struct {
	*pipeline.RunState
	GuidanceSummary *pipeline.GuidanceSummary `json:"guidance_summary,omitempty"`
}

func (s *Server) toolEvents(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID string `json:"run_id"`
		Limit int    `json:"limit"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, invalidParams(err)
		}
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	var events []map[string]any
	if args.RunID != "" {
		if !validRunID(args.RunID) {
			return nil, invalidParams(errors.New("run_id inválido"))
		}
		events = s.readRunEvents(args.RunID)
	} else {
		entries, err := os.ReadDir(s.cfg.RunsDir())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return toolError(err.Error()), nil
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			events = append(events, s.readRunEvents(entry.Name())...)
		}
	}
	sort.Slice(events, func(i, j int) bool {
		left, _ := events[i]["time"].(string)
		right, _ := events[j]["time"].(string)
		if left == right {
			return false
		}
		return left > right
	})
	total := len(events)
	if len(events) > limit {
		events = events[:limit]
	}
	result, err := toolResult(map[string]any{"total": total, "events": events})
	if err != nil {
		return toolError(err.Error()), nil
	}
	return result, nil
}

func (s *Server) readRunEvents(runID string) []map[string]any {
	path := filepath.Join(s.cfg.RunsDir(), runID, "events.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	events := make([]map[string]any, 0)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		event["run_id"] = runID
		events = append(events, event)
	}
	return events
}

func (s *Server) toolCIStatus(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	run, err := pipeline.LoadRun(s.cfg, args.RunID)
	if err != nil {
		return toolError(err.Error()), nil
	}
	blockers := ""
	if run.CIFix != nil && strings.TrimSpace(run.CIFix.BlockersPath) != "" {
		if data, readErr := os.ReadFile(run.CIFix.BlockersPath); readErr == nil {
			blockers = string(data)
		}
	}
	if blockers == "" {
		if data, readErr := os.ReadFile(filepath.Join(s.cfg.RunsDir(), run.ID, "ci-blockers.md")); readErr == nil {
			blockers = string(data)
		}
	}
	humanFeedback := ""
	if data, readErr := os.ReadFile(filepath.Join(s.cfg.RunsDir(), run.ID, "feedback", "delivery.md")); readErr == nil {
		humanFeedback = string(data)
	}
	value, err := toolResult(map[string]any{
		"run_id":         run.ID,
		"status":         run.Status,
		"stage":          run.Stage,
		"pr_url":         run.PRURL,
		"ci_fix":         run.CIFix,
		"ci_logs":        ciLogsMetadata(run.CIFix),
		"blockers":       blockers,
		"human_feedback": humanFeedback,
	})
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func ciLogsMetadata(state *pipeline.CIFixState) map[string]pipeline.CILogState {
	if state == nil {
		return nil
	}
	return state.CILogs
}

type ciLogResponse struct {
	RunID             string `json:"run_id"`
	Check             string `json:"check"`
	Provider          string `json:"provider,omitempty"`
	ProviderRunID     string `json:"provider_run_id,omitempty"`
	ProviderJobID     string `json:"provider_job_id,omitempty"`
	URL               string `json:"url,omitempty"`
	Conclusion        string `json:"conclusion,omitempty"`
	LogPath           string `json:"log_path,omitempty"`
	Log               string `json:"log,omitempty"`
	Truncated         bool   `json:"truncated"`
	OriginalBytes     int    `json:"original_bytes,omitempty"`
	Source            string `json:"source,omitempty"`
	Transient         bool   `json:"transient"`
	Status            string `json:"status,omitempty"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
	Error             string `json:"error,omitempty"`
}

func (s *Server) toolCILog(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID    string `json:"run_id"`
		Check    string `json:"check"`
		Fetch    *bool  `json:"fetch"`
		MaxBytes int    `json:"max_bytes"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	run, err := pipeline.LoadRun(s.cfg, args.RunID)
	if err != nil {
		return toolError(err.Error()), nil
	}

	check := strings.TrimSpace(args.Check)
	if check == "" && run.CIFix != nil {
		check = strings.TrimSpace(run.CIFix.LastCheck)
		if check == "" && len(run.CIFix.CILogs) == 1 {
			for name := range run.CIFix.CILogs {
				check = name
			}
		}
	}

	maxBytes := args.MaxBytes
	if maxBytes <= 0 {
		maxBytes = ci.DefaultMaxLogBytes
	}
	if maxBytes < 1024 {
		maxBytes = 1024
	}
	if maxBytes > ci.HardMaxLogBytes {
		maxBytes = ci.HardMaxLogBytes
	}

	resp := ciLogResponse{RunID: run.ID, Check: check}
	if check == "" {
		resp.Error = "check não informado e não foi possível inferir da run"
		return ciLogToolResult(resp)
	}

	var entry pipeline.CILogState
	hasEntry := false
	if run.CIFix != nil {
		entry, hasEntry = run.CIFix.CILogs[check]
	}
	if hasEntry {
		resp.Provider = entry.Provider
		resp.ProviderRunID = entry.ProviderRunID
		resp.ProviderJobID = entry.ProviderJobID
		resp.URL = entry.URL
		resp.Conclusion = entry.Conclusion
		resp.LogPath = entry.Path
		resp.Truncated = entry.Truncated
		resp.OriginalBytes = entry.OriginalBytes
	}
	if run.CIFix != nil {
		if resp.ProviderRunID == "" {
			resp.ProviderRunID = strings.TrimSpace(run.CIFix.LastRunID)
		}
		if resp.ProviderJobID == "" {
			resp.ProviderJobID = strings.TrimSpace(run.CIFix.LastJobID)
		}
	}
	if resp.Provider == "" {
		resp.Provider = "github"
	}

	if content, path, ok := s.readPersistedCILog(run, check, entry); ok {
		logText, truncated, originalBytes := ci.TruncateLog(ci.RedactSecrets(content), maxBytes)
		resp.Log = logText
		resp.Truncated = truncated || entry.Truncated
		if entry.Truncated && entry.OriginalBytes > 0 && !truncated {
			resp.OriginalBytes = entry.OriginalBytes
		} else {
			resp.OriginalBytes = originalBytes
		}
		resp.LogPath = path
		resp.Source = "persisted"
		return ciLogToolResult(resp)
	}

	fetch := true
	if args.Fetch != nil {
		fetch = *args.Fetch
	}
	if !fetch {
		resp.Error = "log de CI não persistido; use fetch=true para buscar sob demanda"
		return ciLogToolResult(resp)
	}

	req := ci.LogRequest{
		Provider:   resp.Provider,
		Workdir:    run.Worktree,
		Repository: pipeline.RepositoryFromPRURL(run.PRURL),
		CheckName:  check,
		CheckURL:   entry.URL,
		Conclusion: entry.Conclusion,
		RunID:      entry.ProviderRunID,
		JobID:      entry.ProviderJobID,
	}
	if run.CIFix != nil {
		if req.RunID == "" {
			req.RunID = strings.TrimSpace(run.CIFix.LastRunID)
		}
		if req.JobID == "" {
			req.JobID = strings.TrimSpace(run.CIFix.LastJobID)
		}
	}
	if strings.TrimSpace(req.CheckURL) == "" && req.RunID == "" {
		resp.Error = "sem log persistido e sem URL de check ou run id para buscar o log do CI"
		return ciLogToolResult(resp)
	}

	result, fetchErr := s.ciLogProvider().FetchFailureLog(ctx, req)
	if result.Metadata.Provider != "" {
		resp.Provider = result.Metadata.Provider
	}
	if result.Metadata.ProviderRunID != "" {
		resp.ProviderRunID = result.Metadata.ProviderRunID
	}
	if result.Metadata.ProviderJobID != "" {
		resp.ProviderJobID = result.Metadata.ProviderJobID
	}
	if result.Metadata.URL != "" {
		resp.URL = result.Metadata.URL
	}
	if result.Metadata.Conclusion != "" {
		resp.Conclusion = result.Metadata.Conclusion
	}
	if fetchErr != nil {
		if errors.Is(fetchErr, ci.ErrTransient) {
			resp.Transient = true
			resp.Status = firstNonEmpty(result.Status, "in_progress")
			resp.RetryAfterSeconds = s.ciRetryAfterSeconds()
			resp.Error = fetchErr.Error()
			return ciLogToolResult(resp)
		}
		resp.Error = fetchErr.Error()
		return ciLogToolResult(resp)
	}

	logText, truncated, originalBytes := ci.TruncateLog(ci.RedactSecrets(result.Log), maxBytes)
	resp.Log = logText
	resp.Truncated = truncated || result.Truncated
	if result.Truncated && result.OriginalBytes > 0 && !truncated {
		resp.OriginalBytes = result.OriginalBytes
	} else {
		resp.OriginalBytes = originalBytes
	}
	resp.Source = "on_demand"
	resp.Status = firstNonEmpty(result.Status, "completed")
	return ciLogToolResult(resp)
}

func ciLogToolResult(resp ciLogResponse) (any, *rpcError) {
	value, err := toolResult(resp)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) readPersistedCILog(run *pipeline.RunState, check string, entry pipeline.CILogState) (string, string, bool) {
	return pipeline.ReadPersistedCILog(s.cfg, run, check, entry)
}

func (s *Server) ciRetryAfterSeconds() int {
	poll := s.cfg.Delivery.CIPollInterval.Std()
	if poll <= 0 {
		poll = 10 * time.Second
	}
	seconds := int(poll / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	return seconds
}

func (s *Server) toolCIDecision(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		RunID    string `json:"run_id"`
		Decision string `json:"decision"`
		Feedback string `json:"feedback"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	feedbackPath, err := control.SetDeliveryFeedback(s.cfg, args.RunID, args.Decision, args.Feedback)
	if err != nil {
		return toolError(err.Error()), nil
	}
	if _, active := control.DaemonActive(s.cfg, 15*time.Second); !active {
		return toolError("daemon não está ativo; inicie aiw daemon para processar a decisão"), nil
	}
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	operation, ok, err := store.EnqueueIfIdle(control.ActionResume, args.RunID, map[string]any{}, nil)
	if err != nil {
		return toolError(err.Error()), nil
	}
	if !ok {
		return toolError(busyRunMessage(args.RunID)), nil
	}
	value, err := toolResult(map[string]any{"operation": operation, "feedback_path": feedbackPath})
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolGuide(raw json.RawMessage) (any, *rpcError) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, invalidParams(err)
	}
	var args struct {
		RunID    string `json:"run_id"`
		Feedback string `json:"feedback"`
		Confirm  bool   `json:"confirm"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	if !args.Confirm {
		return toolError("guide exige confirm=true"), nil
	}
	if err := control.ValidateRunID(args.RunID); err != nil {
		return nil, invalidParams(err)
	}
	if strings.TrimSpace(args.Feedback) == "" {
		return toolError("orientação vazia: informe um texto não vazio"), nil
	}
	var roundsPtr *int
	if rawRounds, present := fields["rounds"]; present {
		trimmed := strings.TrimSpace(string(rawRounds))
		if trimmed == "" || trimmed == "null" {
			return toolError("rounds inválido: esperado inteiro maior que zero"), nil
		}
		var n int64
		if err := json.Unmarshal(rawRounds, &n); err != nil {
			return toolError("rounds inválido: esperado inteiro maior que zero"), nil
		}
		if n <= 0 {
			return toolError("rounds inválido: esperado inteiro maior que zero"), nil
		}
		value := int(n)
		roundsPtr = &value
	}
	run, err := pipeline.LoadRun(s.cfg, args.RunID)
	if err != nil {
		return toolError("run não encontrada: " + err.Error()), nil
	}
	if run.Status != "paused" || run.Stage != "deliver" {
		return toolError(fmt.Sprintf("run %s está %s no estágio %s; orientação exige run pausada em delivery (deliver)", args.RunID, run.Status, run.Stage)), nil
	}
	info, active := control.DaemonActive(s.cfg, 15*time.Second)
	if !active {
		return toolError("daemon não está ativo; inicie aiw daemon para processar operações assíncronas"), nil
	}
	store, err := control.OpenOperationStore(s.cfg)
	if err != nil {
		return toolError(err.Error()), nil
	}
	var guideResult control.GuideResult
	operation, ok, err := store.EnqueueIfIdle(control.ActionResume, args.RunID, map[string]any{}, func() error {
		result, guideErr := control.Guide(s.cfg, args.RunID, args.Feedback, roundsPtr, pipeline.GuidanceChannelMCP)
		if guideErr != nil {
			return guideErr
		}
		guideResult = result
		return nil
	})
	if err != nil {
		return toolError(err.Error()), nil
	}
	if !ok {
		return toolError(busyRunMessage(args.RunID)), nil
	}
	message := fmt.Sprintf("orientação registrada: rounds=%d origem=%s", guideResult.Rounds, guideResult.Origin)
	if guideResult.Warning != "" {
		message += "\n" + guideResult.Warning
	}
	result := map[string]any{
		"run_id":    guideResult.RunID,
		"rounds":    guideResult.Rounds,
		"origin":    guideResult.Origin,
		"actor":     guideResult.Actor,
		"channel":   guideResult.Channel,
		"at":        guideResult.At,
		"operation": operation,
		"daemon":    info,
		"message":   message,
	}
	if len(guideResult.ReviewDecisionRequired) > 0 {
		result["review_decision_required"] = guideResult.ReviewDecisionRequired
	}
	if guideResult.Warning != "" {
		result["warning"] = guideResult.Warning
	}
	value, err := toolResult(result)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}
