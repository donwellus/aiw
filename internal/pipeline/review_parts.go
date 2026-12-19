package pipeline

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/donwellus/aiw/prompts"
)

const reviewTestLogLimit = 30000

// applyReviewTestLog preenche o log de testes no dado de revisão, truncando de
// forma explícita (sem sufixo isolado) e expondo bytes exibidos/total.
func applyReviewTestLog(data *prompts.Data, testLog string) {
	data.TestLogTotalBytes = len(testLog)
	if len(testLog) > reviewTestLogLimit {
		data.TestLog = testLog[:reviewTestLogLimit]
		data.TestLogTruncated = true
		data.TestLogShownBytes = reviewTestLogLimit
		return
	}
	data.TestLog = testLog
	data.TestLogTruncated = false
	data.TestLogShownBytes = len(testLog)
}

// removeReviewArtifact apaga o artefato alvo antes de uma chamada ao engine
// para que resíduos de rodadas anteriores não mascarem falha/fallback.
func (p *Pipeline) removeReviewArtifact(run *RunState, artifactName string) error {
	err := os.Remove(p.workArtifact(run, artifactName))
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// finalizeReviewArtifact lê o artefato produzido pelo engine nesta passada ou
// aplica fallback para a saída textual; sem nenhum dos dois retorna erro claro.
func (p *Pipeline) finalizeReviewArtifact(run *RunState, artifactName, output, engineName string) (string, error) {
	artifactPath := p.workArtifact(run, artifactName)
	content, err := os.ReadFile(artifactPath)
	if err == nil && strings.TrimSpace(string(content)) != "" {
		return string(content), nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if strings.TrimSpace(output) != "" {
		p.writeWork(run, artifactName, output+"\n")
		data, readErr := os.ReadFile(artifactPath)
		if readErr != nil {
			return "", readErr
		}
		return string(data), nil
	}
	return "", fmt.Errorf("engine %s não gerou %s nem retornou saída", engineName, artifactName)
}

func assembleReviewFinal(reviewBody, coverage string) string {
	body := strings.TrimRight(reviewBody, "\n")
	cov := strings.TrimRight(coverage, "\n")
	if body == "" {
		return cov + "\n"
	}
	return body + "\n\n" + cov + "\n"
}
