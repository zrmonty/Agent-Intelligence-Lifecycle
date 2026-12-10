package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/cache"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/config"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/fingerprint"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/icm"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/intel"
	"github.com/zrmonty/Agent-Intelligence-Lifecycle/internal/skill"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Server exposes the AILC intelligence cache over stdio JSON-RPC 2.0 (Model Context Protocol).
type Server struct {
	RepoRoot string
	Config   *config.Config
	Store    *cache.Store
}

// Serve runs the stdio MCP loop until EOF or context cancellation.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(out)

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				Error:   &rpcError{Code: -32700, Message: "parse error: " + err.Error()},
			})
			continue
		}

		// Notifications have no ID and expect no response.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}

		resp := s.handle(ctx, req)
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (s *Server) handle(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]string{
					"name":    "ailc-intelligence-cache",
					"version": "1.0.0",
				},
			},
		}

	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": toolDefinitions()},
		}

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return errResp(req.ID, -32602, "invalid params: "+err.Error())
		}
		if s.Store == nil || s.Config == nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"content": []map[string]any{
						{"type": "text", "text": "AILC is not initialized in this directory. Run 'ailc init' in your project root to enable the intelligence cache."},
					},
					"isError": true,
				},
			}
		}
		text, isErr := s.callTool(ctx, params.Name, params.Arguments)
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"content": []map[string]string{{"type": "text", "text": text}},
				"isError": isErr,
			},
		}

	default:
		return errResp(req.ID, -32601, "method not found: "+req.Method)
	}
}

func (s *Server) callTool(ctx context.Context, name string, rawArgs json.RawMessage) (string, bool) {
	switch name {
	case "lookup":
		var args struct {
			Query string `json:"query"`
			Kind  string `json:"kind"`
			Tag   string `json:"tag"`
			Limit int    `json:"limit"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		if strings.TrimSpace(args.Query) == "" {
			return "query is required", true
		}
		if s.Config.ICM.Enabled && s.Config.ICM.AutoSync {
			_, _ = icm.Sync(s.RepoRoot, s.Config, s.Store, false)
		}
		results, err := s.Store.Search(args.Query, cache.SearchOptions{
			Kind:     args.Kind,
			Tag:      args.Tag,
			Limit:    args.Limit,
			RepoRoot: s.RepoRoot,
		})
		if err != nil {
			return err.Error(), true
		}
		if len(results) == 0 {
			return "No matching cached intelligence found.", false
		}
		var b strings.Builder
		for _, r := range results {
			fmt.Fprintf(&b, "### [%s] %s (score=%.2f)\n%s\n\n", r.Entry.Kind, r.Entry.Key, r.Score, r.Content)
		}
		return b.String(), false

	case "get_context_pack":
		var args struct {
			Layers []int    `json:"layers"`
			Kinds  []string `json:"kinds"`
		}
		_ = json.Unmarshal(rawArgs, &args)
		var b strings.Builder
		if md, _, err := intel.GetOrScanRepoMap(s.RepoRoot, s.Store, s.Config.Project.IgnoreDirs, s.Config.Cache.ParsedDefaultTTL(), false); err == nil {
			b.WriteString("## Repository Map\n\n" + md + "\n")
		}
		if s.Config.ICM.Enabled {
			if s.Config.ICM.AutoSync {
				_, _ = icm.Sync(s.RepoRoot, s.Config, s.Store, false)
			}
			layers := args.Layers
			if len(layers) == 0 {
				layers = []int{0, 1, 4}
			}
			if items, err := icm.CollectLayers(s.Store, layers); err == nil {
				for _, it := range items {
					fmt.Fprintf(&b, "### [%s] %s\n%s\n\n", it.Kind, it.Key, it.Content)
				}
			}
		}
		kinds := args.Kinds
		if len(kinds) == 0 {
			kinds = []string{cache.KindDecision, cache.KindResearch}
		}
		if items, err := intel.CollectIntel(s.Store, kinds, nil); err == nil {
			for _, it := range items {
				fmt.Fprintf(&b, "### [%s] %s\n%s\n\n", it.Kind, it.Key, it.Content)
			}
		}
		return b.String(), false

	case "store_decision":
		var args struct {
			Key     string   `json:"key"`
			Kind    string   `json:"kind"`
			Content string   `json:"content"`
			Tags    []string `json:"tags"`
			Pin     *bool    `json:"pin"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return err.Error(), true
		}
		if strings.TrimSpace(args.Key) == "" || strings.TrimSpace(args.Content) == "" {
			return "key and content are required", true
		}
		kind := args.Kind
		if kind == "" {
			kind = cache.KindDecision
		}
		pin := true
		if args.Pin != nil {
			pin = *args.Pin
		}
		gitState := fingerprint.InspectGit(s.RepoRoot)
		entry, mergedInto, err := s.Store.PutOrMerge(cache.PutOptions{
			Key:         args.Key,
			Kind:        kind,
			Format:      "md",
			Fingerprint: fingerprint.Composite(args.Key, fingerprint.HashString(args.Content)),
			GitSHA:      gitState.HEAD,
			Pinned:      pin,
			Tags:        args.Tags,
			Metadata:    map[string]string{"author": fingerprint.GitAuthor(s.RepoRoot)},
			TTL:         s.Config.Cache.ParsedDefaultTTL(),
			Content:     []byte(args.Content),
		}, 0.85)
		if err != nil {
			return err.Error(), true
		}
		if mergedInto != "" {
			return fmt.Sprintf("Merged near-duplicate into %s [%s] (pinned=%v) -> %s", entry.Key, entry.Kind, entry.Pinned, entry.ArtifactPath), false
		}
		return fmt.Sprintf("Stored %s [%s] (pinned=%v) -> %s", entry.Key, entry.Kind, entry.Pinned, entry.ArtifactPath), false

	case "run_skill":
		var args struct {
			Name     string   `json:"name"`
			Args     []string `json:"args"`
			SelfHeal bool     `json:"self_heal"`
		}
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return err.Error(), true
		}
		res, err := skill.Run(ctx, s.Store, s.Config, s.RepoRoot, skill.RunOptions{
			Name:     args.Name,
			Args:     args.Args,
			SelfHeal: args.SelfHeal,
		})
		if err != nil {
			return err.Error(), true
		}
		return res.Stdout, false

	case "cache_stats":
		st, err := s.Store.Stats()
		if err != nil {
			return err.Error(), true
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		return string(b), false

	default:
		return "unknown tool: " + name, true
	}
}

func errResp(id json.RawMessage, code int, msg string) rpcResponse {
	return rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: msg},
	}
}

func toolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "lookup",
			"description": "Search the local AILC intelligence cache (decisions, research, ICM layers, repo maps, skills) using FTS5 full-text search.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query"},
					"kind":  map[string]any{"type": "string", "description": "Optional kind filter (decision, research, icm-doc, skill, repo-map)"},
					"tag":   map[string]any{"type": "string", "description": "Optional tag filter"},
					"limit": map[string]any{"type": "integer", "description": "Max results (default 5)"},
				},
				"required": []string{"query"},
			},
		},
		{
			"name":        "get_context_pack",
			"description": "Return a warm context bundle containing the cached repo map, requested ICM layers, and cached architectural decisions.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"layers": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "ICM layers to include (default [0, 1, 4])"},
					"kinds":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Cache kinds to include"},
				},
			},
		},
		{
			"name":        "store_decision",
			"description": "Store a durable architectural decision or research note in the local AILC intelligence cache.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"key":     map[string]any{"type": "string", "description": "Unique key, e.g. decision:auth-pkce"},
					"kind":    map[string]any{"type": "string", "description": "Kind: decision (default) or research"},
					"content": map[string]any{"type": "string", "description": "Markdown content"},
					"tags":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"pin":     map[string]any{"type": "boolean", "description": "Pin so stale invalidation preserves it (default true)"},
				},
				"required": []string{"key", "content"},
			},
		},
		{
			"name":        "run_skill",
			"description": "Execute a cached L3 parameterized executable skill locally.",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"name":      map[string]any{"type": "string", "description": "Skill name"},
					"args":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"self_heal": map[string]any{"type": "boolean", "description": "Attempt repair via configured agent adapter on failure"},
				},
				"required": []string{"name"},
			},
		},
		{
			"name":        "cache_stats",
			"description": "Return cache entry counts, hit totals, and disk size.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}
