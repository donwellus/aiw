package pipeline

import (
	"context"
	"errors"
	"strings"

	"github.com/donwellus/aiw/internal/reviewers"
	"github.com/donwellus/aiw/internal/worktree"
)

// requestPRReviewers pede review no PR recém-criado quando delivery.reviewers
// está configurado. Qualquer falha vira aviso + evento, nunca erro de entrega.
func (p *Pipeline) requestPRReviewers(ctx context.Context, run *RunState, wt *worktree.Worktree) {
	if p == nil || p.Cfg == nil || run == nil || strings.TrimSpace(run.PRURL) == "" {
		return
	}
	rc := p.Cfg.Delivery.Reviewers
	if !rc.Enabled() {
		return
	}
	source := rc.Mode()
	if err := rc.Validate(); err != nil {
		p.reviewersFailed(run, source, nil, err)
		return
	}
	if wt == nil || strings.TrimSpace(wt.Path) == "" {
		p.reviewersFailed(run, source, nil, errors.New("worktree ausente"))
		return
	}

	author, loginErr := reviewers.Login(ctx, wt.Path)
	if loginErr != nil && p.Log != nil {
		p.Log.Warn("não foi possível resolver o login do autor; pedindo review sem excluí-lo",
			"pr_url", run.PRURL, "error", loginErr)
	}

	var logins []string
	if rc.Auto {
		files, err := wt.ChangedFiles(ctx)
		if err != nil {
			p.reviewersFailed(run, source, nil, err)
			return
		}
		history, err := reviewers.History(ctx, wt.Path)
		if err != nil {
			p.reviewersFailed(run, source, nil, err)
			return
		}
		logins = reviewers.SelectAuto(
			history,
			reviewers.Directories(files),
			author,
			p.Cfg.Delivery.ReviewersCountValue(),
		)
	} else {
		logins = reviewers.SelectList(rc.Logins, author)
	}

	if len(logins) == 0 {
		return
	}
	if err := reviewers.Request(ctx, wt.Path, run.PRURL, logins); err != nil {
		p.reviewersFailed(run, source, logins, err)
	}
}

// reviewersFailed registra a falha não bloqueante do pedido de review no log e
// no events.jsonl da run.
func (p *Pipeline) reviewersFailed(run *RunState, source string, logins []string, err error) {
	if logins == nil {
		logins = []string{}
	}
	if p.Log != nil {
		p.Log.Warn("falha ao pedir revisores do PR",
			"pr_url", run.PRURL, "source", source, "reviewers", logins, "error", err)
	}
	message := ""
	if err != nil {
		message = err.Error()
	}
	appendEvent(p.runDir(run), "delivery.reviewers_failed", map[string]any{
		"pr_url":    run.PRURL,
		"source":    source,
		"reviewers": logins,
		"error":     message,
	})
}
