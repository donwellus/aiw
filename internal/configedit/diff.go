package configedit

import (
	"fmt"
	"strings"
)

const diffContext = 3
const diffMaxLines = 5000
const diffMaxCells = 4_000_000

type diffOp struct {
	kind      byte
	text      string
	oldBefore int
	newBefore int
}

// unifiedDiff gera um diff unificado com contexto 3 entre dois conteúdos.
func unifiedDiff(relPath string, oldBytes, newBytes []byte) string {
	oldLines := splitLines(oldBytes)
	newLines := splitLines(newBytes)
	ops := buildDiffOps(oldLines, newLines)
	changed := make([]int, 0)
	for index, op := range ops {
		if op.kind != ' ' {
			changed = append(changed, index)
		}
	}
	if len(changed) == 0 {
		return ""
	}
	relPath = strings.ReplaceAll(relPath, "\\", "/")
	var builder strings.Builder
	fmt.Fprintf(&builder, "--- a/%s\n", relPath)
	fmt.Fprintf(&builder, "+++ b/%s\n", relPath)
	for i := 0; i < len(changed); {
		start := changed[i] - diffContext
		if start < 0 {
			start = 0
		}
		end := changed[i] + diffContext
		j := i
		for j+1 < len(changed) && changed[j+1]-diffContext <= end {
			end = changed[j+1] + diffContext
			j++
		}
		if end >= len(ops) {
			end = len(ops) - 1
		}
		writeHunk(&builder, ops, start, end)
		i = j + 1
	}
	return builder.String()
}

func splitLines(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	lines := strings.Split(string(data), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func buildDiffOps(oldLines, newLines []string) []diffOp {
	if len(oldLines) > diffMaxLines || len(newLines) > diffMaxLines ||
		len(oldLines)*len(newLines) > diffMaxCells {
		return replacementOps(oldLines, newLines)
	}
	n, m := len(oldLines), len(newLines)
	dp := make([][]int32, n+1)
	for i := range dp {
		dp[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if oldLines[i] == newLines[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	ops := make([]diffOp, 0, n+m)
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && oldLines[i] == newLines[j]:
			ops = append(ops, diffOp{kind: ' ', text: oldLines[i], oldBefore: i, newBefore: j})
			i++
			j++
		case j < m && (i == n || dp[i][j+1] > dp[i+1][j]):
			ops = append(ops, diffOp{kind: '+', text: newLines[j], oldBefore: i, newBefore: j})
			j++
		default:
			ops = append(ops, diffOp{kind: '-', text: oldLines[i], oldBefore: i, newBefore: j})
			i++
		}
	}
	return ops
}

func replacementOps(oldLines, newLines []string) []diffOp {
	ops := make([]diffOp, 0, len(oldLines)+len(newLines))
	for i, line := range oldLines {
		ops = append(ops, diffOp{kind: '-', text: line, oldBefore: i, newBefore: 0})
	}
	for j, line := range newLines {
		ops = append(ops, diffOp{kind: '+', text: line, oldBefore: len(oldLines), newBefore: j})
	}
	return ops
}

func writeHunk(builder *strings.Builder, ops []diffOp, start, end int) {
	oldStart := ops[start].oldBefore + 1
	newStart := ops[start].newBefore + 1
	oldCount, newCount := 0, 0
	for _, op := range ops[start : end+1] {
		if op.kind != '+' {
			oldCount++
		}
		if op.kind != '-' {
			newCount++
		}
	}
	if oldCount == 0 {
		oldStart = ops[start].oldBefore
	}
	if newCount == 0 {
		newStart = ops[start].newBefore
	}
	fmt.Fprintf(builder, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
	for _, op := range ops[start : end+1] {
		fmt.Fprintf(builder, "%c%s\n", op.kind, op.text)
	}
}
