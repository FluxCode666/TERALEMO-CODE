package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/outbound"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"golang.org/x/sync/errgroup"
)

const (
	geminiLeasePath         = EndpointGeminiEnvironments + ":leaseInteractions"
	geminiRuntimePath       = EndpointGeminiInteractions + ":streamForEnvironmentRuntime"
	geminiRuntimeFrameLimit = 32 << 20
)

// GeminiEnvironmentRuntime authenticates the gateway key and binds the runtime
// to an existing environment or interaction before forwarding worker traffic.
func (h *GatewayHandler) GeminiEnvironmentRuntime(c *gin.Context) {
	r := h.geminiAPIRequest(c)
	if r == nil {
		return
	}
	r.path = c.Request.URL.Path
	switch r.path {
	case geminiLeasePath:
		if !r.readJSON() {
			return
		}
		r.leaseInteractions()
	case geminiRuntimePath:
		if !strings.EqualFold(c.GetHeader("Upgrade"), "websocket") {
			googleError(c, 400, "Expected a WebSocket upgrade")
			return
		}
		rec := r.runtimeToken(service.GeminiResourceTypeInteraction, c.GetHeader("X-Goog-Lease-Token"))
		if rec == nil || !r.resolveRuntimeEnvironment("") {
			return
		}
		r.runtimeInteraction = rec
		r.forward(nil)
	default:
		googleError(c, 404, "Unknown Gemini runtime action")
	}
}

func (r *geminiAPIRequest) runtimeToken(kind, token string) *service.GeminiAPIResource {
	record, err := r.h.geminiResources.ResolveRuntimeToken(r.c.Request.Context(), r.key, kind, token)
	if err != nil {
		r.resourceError(err)
		return nil
	}
	if !r.bind(record.AccountID) {
		return nil
	}
	return record
}

func (r *geminiAPIRequest) resolveRuntimeEnvironment(id string) bool {
	if header := r.c.GetHeader("X-Goog-Environment-Id"); header != "" {
		if id != "" && id != header {
			googleError(r.c, 400, "Environment ID mismatch")
			return false
		}
		id = header
	}
	if key := r.c.GetHeader("X-Goog-Environment-Key"); key != "" {
		r.runtimeEnvironment = r.runtimeToken(service.GeminiResourceTypeEnvironment, key)
		if r.runtimeEnvironment == nil {
			return false
		}
		if id != "" && id != r.runtimeEnvironment.PublicID {
			r.resourceError(service.ErrGeminiAPIResourceNotFound)
			return false
		}
	} else if id != "" {
		r.runtimeEnvironment = r.resolve(service.GeminiResourceTypeEnvironment, id)
		if r.runtimeEnvironment == nil {
			return false
		}
	}
	return true
}

func (r *geminiAPIRequest) setRuntimeHeaders(headers http.Header) {
	if r.runtimeEnvironment != nil {
		headers.Set("X-Goog-Environment-Id", r.runtimeEnvironment.UpstreamID)
	}
	for _, name := range []string{"X-Goog-Environment-Key", "X-Goog-Worker-Id", "Api-Revision"} {
		if v := r.c.GetHeader(name); v != "" {
			headers.Set(name, v)
		}
	}
	if r.runtimeInteraction != nil {
		headers.Set("X-Goog-Lease-Token", r.c.GetHeader("X-Goog-Lease-Token"))
	}
}

func (r *geminiAPIRequest) leaseInteractions() {
	var body struct {
		WorkerID      string `json:"worker_id,omitempty"`
		EnvironmentID string `json:"environment_id,omitempty"`
		MaxNew        *int32 `json:"max_new_interactions,omitempty"`
		Active        []struct {
			ID    string `json:"interaction_id"`
			Token string `json:"lease_token,omitempty"`
		} `json:"active_leases,omitempty"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		googleError(r.c, 400, "Invalid lease request")
		return
	}
	if !r.resolveRuntimeEnvironment(body.EnvironmentID) {
		return
	}
	for i, entry := range body.Active {
		rec := r.runtimeToken(service.GeminiResourceTypeInteraction, entry.Token)
		if rec == nil {
			return
		}
		if entry.ID != rec.PublicID {
			r.resourceError(service.ErrGeminiAPIResourceNotFound)
			return
		}
		body.Active[i].ID = rec.UpstreamID
	}
	if r.runtimeEnvironment != nil {
		body.EnvironmentID = r.runtimeEnvironment.UpstreamID
	} else if len(body.Active) == 0 || body.MaxNew == nil || *body.MaxNew != 0 {
		// Without an environment scope Google leases work from the entire project.
		r.projectResource = true
	}
	r.body, _ = json.Marshal(body)
	r.forward(r.leaseResponse)
}

func (r *geminiAPIRequest) leaseResponse(resp *http.Response) {
	data, ok := r.readResponse(resp)
	if !ok {
		return
	}
	var doc map[string]any
	if err := decodeGeminiObject(data, &doc); err != nil {
		googleError(r.c, 502, "Invalid lease response")
		return
	}
	leases, _ := doc["leases"].([]any)
	ctx := r.c.Request.Context()
	for _, raw := range leases {
		lease, _ := raw.(map[string]any)
		id, _ := lease["interaction_id"].(string)
		token, _ := lease["lease_token"].(string)
		rec, err := r.h.geminiResources.ResolveByUpstream(ctx, r.key.ID, r.account.ID, service.GeminiResourceTypeInteraction, id)
		if err != nil || rec.GroupID != *r.key.GroupID || rec.UserID != r.subject.UserID {
			r.resourceError(service.ErrGeminiAPIResourceNotFound)
			return
		}
		lease["interaction_id"] = rec.PublicID
		env := r.runtimeEnvironment
		if envID, _ := lease["environment_id"].(string); envID != "" {
			if env == nil {
				env, err = r.h.geminiResources.ResolveByUpstream(ctx, r.key.ID, r.account.ID, service.GeminiResourceTypeEnvironment, envID)
			}
			if err != nil || env.GroupID != *r.key.GroupID || env.UserID != r.subject.UserID || env.UpstreamID != envID {
				r.resourceError(service.ErrGeminiAPIResourceNotFound)
				return
			}
			lease["environment_id"] = env.PublicID
		}
		if key, _ := lease["environment_key"].(string); key != "" {
			if err := r.h.geminiResources.BindRuntimeToken(ctx, env, key); err != nil {
				r.resourceError(err)
				return
			}
		}
		if token != "" {
			if err := r.h.geminiResources.BindRuntimeToken(ctx, rec, token); err != nil {
				r.resourceError(err)
				return
			}
		}
	}
	r.c.JSON(resp.StatusCode, doc)
}

func decodeGeminiObject(data []byte, dst *map[string]any) error {
	if !json.Valid(data) {
		return errors.New("invalid Gemini object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(dst); err != nil || *dst == nil {
		return errors.New("invalid Gemini object")
	}
	return nil
}

func (r *geminiAPIRequest) dialRuntime(ctx context.Context) (*websocket.Conn, error) {
	compat := r.h.geminiCompatService
	base, err := compat.ResolveGeminiAIStudioBaseURL(r.account)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+geminiRuntimePath, nil)
	if err != nil {
		return nil, err
	}
	if err = compat.ApplyGeminiAIStudioAuth(ctx, req, r.account); err != nil {
		return nil, err
	}
	r.setRuntimeHeaders(req.Header)
	transport := outbound.NewTransport()
	if r.account.ProxyID != nil && r.account.Proxy != nil {
		_, proxy, err := proxyurl.Parse(r.account.Proxy.URL())
		if err != nil {
			return nil, err
		}
		transport.Proxy = http.ProxyURL(proxy)
	}
	client := &http.Client{Transport: outbound.WrapTransport(transport), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(dialCtx, req.URL.String(), &websocket.DialOptions{HTTPClient: client, HTTPHeader: req.Header})
	if err != nil && resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	return conn, err
}

func (r *geminiAPIRequest) streamRuntime(ctx context.Context) {
	upstream, err := r.dialRuntime(ctx)
	if err != nil {
		googleError(r.c, 502, "Gemini runtime connection failed")
		return
	}
	defer func() { _ = upstream.CloseNow() }()
	client, err := websocket.Accept(r.c.Writer, r.c.Request, nil)
	if err != nil {
		return
	}
	defer func() { _ = client.CloseNow() }()
	upstream.SetReadLimit(geminiRuntimeFrameLimit)
	client.SetReadLimit(geminiRuntimeFrameLimit)
	// Bind the first connect frame to the interaction that owns the lease.
	initial, cancel := context.WithTimeout(ctx, 15*time.Second)
	typ, data, err := client.Read(initial)
	cancel()
	var hello map[string]any
	rec := r.runtimeInteraction
	if err != nil || typ != websocket.MessageText || decodeGeminiObject(data, &hello) != nil || hello["event_type"] != "interaction.connect" || hello["id"] != rec.PublicID || hello["events"] != nil {
		_ = client.Close(websocket.StatusPolicyViolation, "Invalid interaction handshake")
		return
	}
	hello["id"] = rec.UpstreamID
	frame, err := json.Marshal(hello)
	if err != nil || upstream.Write(ctx, websocket.MessageText, frame) != nil {
		return
	}
	group, streamCtx := errgroup.WithContext(ctx)
	group.Go(func() error { return relayGeminiRuntime(streamCtx, client, upstream, rec, true) })
	group.Go(func() error { return relayGeminiRuntime(streamCtx, upstream, client, rec, false) })
	_ = group.Wait()
}

func relayGeminiRuntime(ctx context.Context, src, dst *websocket.Conn, rec *service.GeminiAPIResource, fromClient bool) error {
	for {
		kind, data, err := src.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				_ = dst.Close(websocket.StatusNormalClosure, "")
			}
			return err
		}
		if kind != websocket.MessageText {
			return errors.New("expected a JSON runtime event")
		}
		out, err := rewriteGeminiRuntimeFrame(data, rec, fromClient)
		if err != nil {
			return err
		}
		if err := dst.Write(ctx, kind, out); err != nil {
			return err
		}
	}
}

func rewriteGeminiRuntimeFrame(data []byte, rec *service.GeminiAPIResource, fromClient bool) ([]byte, error) {
	var frame map[string]any
	if err := decodeGeminiObject(data, &frame); err != nil {
		return nil, err
	}
	events := []any{frame}
	if batch, ok := frame["events"]; ok {
		list, ok := batch.([]any)
		if !ok || frame["event_type"] != nil {
			return nil, errors.New("invalid runtime event batch")
		}
		events = list
	}
	for _, raw := range events {
		ev, ok := raw.(map[string]any)
		if !ok || ev["events"] != nil {
			return nil, errors.New("invalid runtime event")
		}
		if fromClient {
			switch ev["event_type"] {
			case "interaction.disconnect", "function_result":
			case nil:
				if len(ev) != 0 {
					return nil, errors.New("invalid runtime heartbeat")
				}
			default:
				return nil, errors.New("unexpected runtime command")
			}
		}
		if id, ok := ev["interaction_id"]; ok {
			if fromClient || id != rec.UpstreamID {
				return nil, errors.New("runtime interaction mismatch")
			}
			ev["interaction_id"] = rec.PublicID
		}
	}
	return json.Marshal(frame)
}
