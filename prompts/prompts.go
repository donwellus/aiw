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

type Data struct {
	Task                   source.Task
	Repo                   string
	Worktree               string
	RunDir                 string
	RunID                  string
	Branch                 string
	Stage                  string
	IntakePath             string
	QuestionsPath          string
	SpecPath               string
	SpecReviewPath         string
	PlanPath               string
	PlanReviewPath         string
	ImplementPath          string
	PRJSONPath             string
	ReviewPath             string
	CorrectionPath         string
	DiffPath               string
	TestLogPath            string
	ResearchPath           string
	TestLog                string
	Diff                   string
	PRPath                 string
	Feedback               string
	HumanFeedback          string
	ReviewRound            int
	ExternalFeedback       string
	ExternalPath           string
	ExternalRound          int
	HumanDecisions         string
	ReviewDecisionFeedback string
	ProportionalDiff       string
	ReviewDecisionSpec     string
	ReviewDecisionPlan     string
	AmendmentID            string
	ConflictFiles          string
	ConflictPath           string
	ConflictRound          int
	CICheck                string
	CIFailure              string
	CIFailurePath          string
	CIFixPath              string
	CIFixRound             int
	Attachments            []string
	TestCommands           []string
	MaxAddedLines          int
	DiffIndex              string
	DiffTotalBytes         int
	DiffLimitBytes         int
	DiffOmitted            bool
	ReviewPartNumber       int
	ReviewPartTotal        int
	ReviewPartFiles        []string
	ReviewDiffPath         string
	ReviewDiffIndex        string
	PreviousReviewPath     string
	ReviewSupportFiles     []string
	ReviewPreviousBlockers []string
	ReviewMode             string
	TestLogTruncated       bool
	TestLogShownBytes      int
	TestLogTotalBytes      int
}
