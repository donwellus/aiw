package mcpserver

import (
	"encoding/json"

	"github.com/donwellus/aiw/internal/configedit"
)

func (s *Server) toolConfigGet() (any, *rpcError) {
	info, err := configedit.Get(s.cfg, s.store)
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(info)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolConfigPreview(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		Set map[string]any `json:"set"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	preview, err := configedit.BuildPreview(s.cfg, s.store, configedit.Patch{Set: args.Set})
	if err != nil {
		return toolError(err.Error()), nil
	}
	value, err := toolResult(preview)
	if err != nil {
		return nil, invalidParams(err)
	}
	return value, nil
}

func (s *Server) toolConfigApply(raw json.RawMessage) (any, *rpcError) {
	var args struct {
		PreviewID string `json:"preview_id"`
		Confirm   bool   `json:"confirm"`
		Reason    string `json:"reason"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, invalidParams(err)
	}
	result, err := configedit.Apply(s.cfg, s.store, configedit.ApplyOptions{
		PreviewID: args.PreviewID,
		Confirm:   args.Confirm,
		Reason:    args.Reason,
		Origin:    configedit.OriginCoordinator,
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
