package diagnose

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/donwellus/aiw/internal/config"
	"github.com/donwellus/aiw/internal/pipeline"
)

func isRegularReadableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	_ = file.Close()
	return true
}

func resolveOpenCodeDBPath() (string, []string) {
	if value, ok := os.LookupEnv("AIW_DIAGNOSE_OPENCODE_DB"); ok {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			if isRegularReadableFile(trimmed) {
				return trimmed, []string{trimmed}
			}
			return "", []string{trimmed}
		}
	}
	searched := make([]string, 0, 2)
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
		path := filepath.Join(xdg, "opencode", "opencode.db")
		searched = append(searched, path)
		if isRegularReadableFile(path) {
			return path, searched
		}
	}
	if home := strings.TrimSpace(os.Getenv("HOME")); home != "" {
		path := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
		searched = append(searched, path)
		if isRegularReadableFile(path) {
			return path, searched
		}
	}
	return "", searched
}

func openOpenCodeDB(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	query := u.Query()
	query.Set("mode", "ro")
	query.Add("_pragma", "query_only(1)")
	query.Add("_pragma", "busy_timeout(200)")
	u.RawQuery = query.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	_, _ = db.ExecContext(ctx, "PRAGMA query_only=ON")
	_, _ = db.ExecContext(ctx, "PRAGMA busy_timeout=200")
	return db, nil
}

func quoteSQLiteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func sqliteTableNames(ctx context.Context, db *sql.DB) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		tables[strings.ToLower(name)] = name
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tables, nil
}

func sqliteTableColumns(ctx context.Context, db *sql.DB, table string) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+quoteSQLiteIdent(table)+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := map[string]string{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		columns[strings.ToLower(name)] = name
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return columns, nil
}

func collectOpenCodeDetails(cfg *config.Config, run *pipeline.RunState, engine, driver string, events []Event, records []map[string]any) EngineDetails {
	detail := EngineDetails{
		Engine:   engine,
		Driver:   driver,
		Source:   "",
		Warnings: []string{},
		Items:    []EngineDetailItem{},
	}
	fail := func(message string) EngineDetails {
		detail.Available = false
		detail.Warnings = append(detail.Warnings, message)
		fallback := artifactEngineItems(cfg, run, engine, events, records)
		if len(fallback) > 0 {
			detail.Items = fallback
			detail.Source = "artifacts"
		} else {
			detail.Items = []EngineDetailItem{}
			detail.Source = ""
		}
		return detail
	}

	dbPath, searched := resolveOpenCodeDBPath()
	if dbPath == "" {
		return fail(fmt.Sprintf("opencode.db não encontrado; caminhos procurados: %s", strings.Join(searched, ", ")))
	}
	db, err := openOpenCodeDB(dbPath)
	if err != nil {
		return fail("opencode.db indisponível/schema não reconhecido: " + err.Error())
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	tables, err := sqliteTableNames(ctx, db)
	if err != nil {
		return fail("opencode.db indisponível/schema não reconhecido: " + err.Error())
	}
	sessionTable, hasSession := tables["session"]
	messageTable, hasMessage := tables["message"]
	if !hasSession || !hasMessage {
		return fail("opencode.db indisponível/schema não reconhecido: tabelas session/message ausentes")
	}
	sessionCols, err := sqliteTableColumns(ctx, db, sessionTable)
	if err != nil {
		return fail("opencode.db indisponível/schema não reconhecido: " + err.Error())
	}
	if sessionCols["id"] == "" {
		return fail("opencode.db indisponível/schema não reconhecido: session sem coluna id")
	}
	messageCols, err := sqliteTableColumns(ctx, db, messageTable)
	if err != nil {
		return fail("opencode.db indisponível/schema não reconhecido: " + err.Error())
	}
	if messageCols["session_id"] == "" || messageCols["data"] == "" {
		return fail("opencode.db indisponível/schema não reconhecido: message sem colunas session_id/data")
	}

	corr := walkEngineCorrelations(engine, events, records)
	sessionIDs := make([]string, 0, len(corr))
	for sessionID := range corr {
		sessionIDs = append(sessionIDs, sessionID)
	}
	if len(sessionIDs) == 0 {
		dirColumn := ""
		for _, candidate := range []string{"directory", "worktree", "project_id", "project", "cwd"} {
			if sessionCols[candidate] != "" {
				dirColumn = sessionCols[candidate]
				break
			}
		}
		if dirColumn != "" && strings.TrimSpace(run.Worktree) != "" {
			orderExpr := "rowid"
			if column := sessionCols["time_created"]; column != "" {
				orderExpr = quoteSQLiteIdent(column)
			}
			query := fmt.Sprintf(
				"SELECT %s FROM %s WHERE %s = ? ORDER BY %s DESC LIMIT 10",
				quoteSQLiteIdent(sessionCols["id"]),
				quoteSQLiteIdent(sessionTable),
				quoteSQLiteIdent(dirColumn),
				orderExpr,
			)
			rows, queryErr := db.QueryContext(ctx, query, run.Worktree)
			if queryErr != nil {
				return fail("opencode.db indisponível/schema não reconhecido: " + queryErr.Error())
			}
			for rows.Next() {
				var id string
				if scanErr := rows.Scan(&id); scanErr == nil && strings.TrimSpace(id) != "" {
					sessionIDs = append(sessionIDs, id)
				}
			}
			if rowsErr := rows.Err(); rowsErr != nil {
				_ = rows.Close()
				return fail("opencode.db indisponível/schema não reconhecido: " + rowsErr.Error())
			}
			_ = rows.Close()
		}
	}
	if len(sessionIDs) == 0 {
		return fail("sem sessão OpenCode identificada em " + dbPath)
	}
	sort.Strings(sessionIDs)

	orderExpr := "rowid"
	if column := messageCols["time_created"]; column != "" {
		orderExpr = quoteSQLiteIdent(column)
	}
	messageQuery := fmt.Sprintf(
		"SELECT %s FROM %s WHERE %s = ? ORDER BY %s DESC LIMIT 20",
		quoteSQLiteIdent(messageCols["data"]),
		quoteSQLiteIdent(messageTable),
		quoteSQLiteIdent(messageCols["session_id"]),
		orderExpr,
	)
	items := make([]EngineDetailItem, 0)
	for _, sessionID := range sessionIDs {
		correlation, ok := corr[sessionID]
		if !ok || correlation == nil {
			correlation = &engineCorrelation{ExitCode: -1, ArtifactPaths: []string{}}
		}
		rows, queryErr := db.QueryContext(ctx, messageQuery, sessionID)
		if queryErr != nil {
			return fail("opencode.db indisponível/schema não reconhecido: " + queryErr.Error())
		}
		messageIndex := 0
		for rows.Next() {
			var rawData any
			if scanErr := rows.Scan(&rawData); scanErr != nil {
				continue
			}
			dataText := rawAnyToString(rawData)
			excerpt, hasError := extractOpenCodeMessage(dataText)
			if strings.TrimSpace(excerpt) == "" {
				continue
			}
			kind := "info"
			if hasError || messageIndex == 0 {
				kind = "error"
			}
			item := EngineDetailItem{
				Stage:         correlation.Stage,
				Step:          correlation.Step,
				SessionID:     sessionID,
				Source:        "opencode_db",
				Kind:          kind,
				Summary:       firstLineOr(excerpt, "mensagem OpenCode"),
				Excerpt:       excerpt,
				ExitCode:      correlation.ExitCode,
				ArtifactPaths: append([]string{}, correlation.ArtifactPaths...),
			}
			if item.ArtifactPaths == nil {
				item.ArtifactPaths = []string{}
			}
			items = append(items, item)
			messageIndex++
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			_ = rows.Close()
			return fail("opencode.db indisponível/schema não reconhecido: " + rowsErr.Error())
		}
		_ = rows.Close()
	}
	if len(items) == 0 {
		return fail("opencode.db sem mensagens legíveis para as sessões da run")
	}
	detail.Available = true
	detail.Source = dbPath
	detail.Items = items
	return detail
}

func rawAnyToString(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case []byte:
		return string(typed)
	default:
		return stringValue(typed)
	}
}

func extractOpenCodeMessage(dataText string) (string, bool) {
	trimmed := strings.TrimSpace(dataText)
	if trimmed == "" {
		return "", false
	}
	var parsed any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return trimmed, false
	}
	texts := make([]string, 0)
	hasError := false
	if object, ok := parsed.(map[string]any); ok {
		if isErr, ok := object["is_error"].(bool); ok && isErr {
			hasError = true
		}
	}
	collectRelevantTexts(parsed, relevantJSONTextKeys, &texts, &hasError, 0)
	return strings.Join(texts, "\n"), hasError
}
