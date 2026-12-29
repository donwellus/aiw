package prompts

import (
	"embed"

	"github.com/donwellus/aiw/internal/source"
)

//go:embed *.md
var FS embed.FS

// JudgeData é o dado de renderização do prompt eval-judge.
type JudgeData struct {
	TaskTitle       string
	TaskDescription string
	Rubric          string
	Spec            string
	Diff            string
}

type EvidenceItem struct {
	EvidenceID      string
	BlockerID       string
	BlockerText     string
	Author          string
	RecordedAt      string
	DiffHash        string
	CurrentDiffHash string
	SourcePath      string
	Content         string
	ShownBytes      int
	TotalBytes      int
	Truncated       bool
	Stale           bool
	OmittedBytes    int
}

// ScopeAmendment é uma emenda de escopo autorizada por humano, exibida no
// prompt de review como escopo normativo adicional.
type ScopeAmendment struct {
	Paths    []string
	Feedback string
	Round    int
}

type Data struct {
	Task                       source.Task
	Repo                       string
	Worktree                   string
	RunDir                     string
	RunID                      string
	Branch                     string
	Stage                      string
	IntakePath                 string
	QuestionsPath              string
	SpecPath                   string
	SpecReviewPath             string
	PlanPath                   string
	PlanReviewPath             string
	ImplementPath              string
	PRJSONPath                 string
	ReviewPath                 string
	CorrectionPath             string
	DiffPath                   string
	TestLogPath                string
	ResearchPath               string
	TestLog                    string
	Diff                       string
	PRPath                     string
	Feedback                   string
	HumanFeedback              string
	Guidance                   string
	ReviewRound                int
	ExternalFeedback           string
	ExternalPath               string
	ExternalRound              int
	ConflictFiles              string
	ConflictPath               string
	ConflictRound              int
	CICheck                    string
	CIFailure                  string
	CIFailurePath              string
	CIFailureStrategy          string
	CIFailureShownBytes        int
	CIFailureTotalBytes        int
	CIFailureTruncated         bool
	CIFailureFailureIndex      []string
	CIFailureOmittedRanges     []string
	CIFixPath                  string
	CIFixRound                 int
	Attachments                []string
	TestCommands               []string
	MaxAddedLines              int
	DiffIndex                  string
	DiffTotalBytes             int
	DiffLimitBytes             int
	DiffOmitted                bool
	ReviewPartNumber           int
	ReviewPartTotal            int
	ReviewPartFiles            []string
	ReviewDiffPath             string
	ReviewDiffIndex            string
	PreviousReviewPath         string
	ReviewSupportFiles         []string
	ReviewPreviousBlockers     []string
	ReviewMode                 string
	TestLogTruncated           bool
	TestLogShownBytes          int
	TestLogTotalBytes          int
	TestLogStrategy            string
	TestLogFailureIndex        []string
	TestLogOmittedRanges       []string
	ReviewEvidence             []EvidenceItem
	ReviewEvidenceShownBytes   int
	ReviewEvidenceTotalBytes   int
	ReviewEvidenceTruncated    bool
	ReviewEvidenceOmittedBytes int
	ScopeClass                 string
	ScopeReason                string
	ScopeShortcut              bool
	ScopeAmendments            []ScopeAmendment
	HumanDecisions             string
	ReviewDecisionFeedback     string
	ProportionalDiff           string
	ReviewDecisionSpec         string
	ReviewDecisionPlan         string
	AmendmentID                string
	ExternalCommitsSummary     string
	ExternalSyncPath           string
	ExternalCommits            string
	ExternalDiff               string
}
