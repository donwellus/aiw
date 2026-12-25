package cli

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"strings"

	"github.com/spf13/cobra"

	"github.com/donwellus/aiw/internal/control"
)

func defaultEvidenceAuthor() string {
	if current, err := user.Current(); err == nil && strings.TrimSpace(current.Username) != "" {
		return strings.TrimSpace(current.Username)
	}
	for _, key := range []string{"USER", "USERNAME"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" {
			return value
		}
	}
	return ""
}

func newEvidenceCommand(opts *rootOptions) *cobra.Command {
	var blockers []string
	var text string
	var file string
	var author string
	cmd := &cobra.Command{
		Use:   "evidence <run-id>",
		Short: "Registra evidência humana para pendências de review sem retomar a run",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			textChanged := cmd.Flags().Changed("text")
			fileChanged := cmd.Flags().Changed("file")
			if textChanged == fileChanged {
				return errors.New("informe exatamente uma fonte: --text ou --file")
			}
			if textChanged && strings.TrimSpace(text) == "" {
				return errors.New("--text não pode ser vazio")
			}
			if fileChanged && strings.TrimSpace(file) == "" {
				return errors.New("--file não pode ser vazio")
			}
			if len(blockers) == 0 {
				return errors.New("informe pelo menos um --blocker <id|índice|texto>")
			}
			if strings.TrimSpace(author) == "" {
				author = defaultEvidenceAuthor()
			}
			if strings.TrimSpace(author) == "" {
				return errors.New("não foi possível determinar o autor; informe --author <nome>")
			}
			cfg, err := opts.loadWithWarnings(cmd)
			if err != nil {
				return err
			}
			result, err := control.RecordEvidence(cfg, control.EvidenceInput{
				RunID:    args[0],
				Blockers: blockers,
				Text:     text,
				FilePath: file,
				Author:   author,
			})
			if err != nil {
				return err
			}
			source := "text"
			if result.Evidence.SourcePath != "" {
				source = "file: " + result.Evidence.SourcePath
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "run %s: evidência %s registrada\n", result.RunID, result.Evidence.ID)
			fmt.Fprintf(out, "bloqueios: %s\n", strings.Join(result.Evidence.BlockerIDs, ", "))
			fmt.Fprintf(out, "autor: %s\n", result.Evidence.Author)
			fmt.Fprintf(out, "hash do diff: %s\n", result.Evidence.DiffHash)
			fmt.Fprintf(out, "origem: %s\n", source)
			fmt.Fprintf(out, "bytes: %d\n", result.Evidence.Bytes)
			fmt.Fprintf(out, "continue com: aiw resume %s\n", result.RunID)
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&blockers, "blocker", nil, "ID estável (b1), índice 1-based ou texto do bloqueio; repetível")
	cmd.Flags().StringVar(&text, "text", "", "Conteúdo da evidência em texto")
	cmd.Flags().StringVar(&file, "file", "", "Arquivo com o conteúdo da evidência")
	cmd.Flags().StringVar(&author, "author", "", "Autor da evidência (default: usuário atual do SO)")
	return cmd
}
