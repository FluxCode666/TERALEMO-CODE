package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"go.uber.org/zap"
)

func (r *geminiAPIRequest) ensureBinding(kind, id, uri string, expiry *time.Time) (*service.GeminiAPIResource, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.c.Request.Context()), 15*time.Second)
	defer cancel()
	return r.h.geminiResources.EnsureUpstreamBinding(ctx, kind, r.subject.UserID, r.key.ID, *r.key.GroupID, r.account.ID, id, uri, expiry)
}

// GeminiUpload handles the resumable protocol. Only the authenticated gateway
// session token is returned to the caller. Chunks stream to the stored URL.
func (h *GatewayHandler) GeminiUpload(c *gin.Context) {
	r := h.geminiAPIRequest(c)
	if r == nil {
		return
	}
	command := strings.ToLower(strings.TrimSpace(c.GetHeader("X-Goog-Upload-Command")))
	r.binary = true
	if token := c.Param("token"); token != "" {
		session, err := h.geminiResources.ResolveUploadSession(c.Request.Context(), r.key.ID, r.key.GroupID, "", token)
		if err != nil {
			r.resourceError(err)
			return
		}
		if !r.bind(session.AccountID) {
			return
		}
		if session.EnvironmentPublicID != "" && r.resolve(service.GeminiResourceTypeEnvironment, session.EnvironmentPublicID) == nil {
			return
		}
		switch strings.ReplaceAll(command, " ", "") {
		case "upload", "upload,finalize", "finalize", "query", "cancel":
		default:
			googleError(c, 400, "Invalid upload command")
			return
		}
		r.uploadURL = session.UpstreamUploadURL
		r.forward(func(resp *http.Response) { r.finishUpload(session, resp, command) })
		return
	}
	if command != "start" || !strings.EqualFold(c.GetHeader("X-Goog-Upload-Protocol"), "resumable") {
		googleError(c, 400, "Expected a resumable upload start request")
		return
	}
	session := &service.GeminiUploadSession{ResourceType: service.GeminiUploadSessionTypeFile, UserID: r.subject.UserID, APIKeyID: r.key.ID, GroupID: *r.key.GroupID, MimeType: c.GetHeader("X-Goog-Upload-Header-Content-Type")}
	r.path = EndpointGeminiUploadFiles
	if id := c.Param("id"); id != "" {
		env := r.resolve(service.GeminiResourceTypeEnvironment, id)
		if env == nil {
			return
		}
		path := strings.TrimPrefix(c.Param("filePath"), "/")
		if !service.IsSafeGeminiRelativeFilePath(path) {
			googleError(c, 400, "Invalid environment file path")
			return
		}
		session.ResourceType, session.EnvironmentPublicID, session.FilePath = service.GeminiUploadSessionTypeEnvironmentFile, env.PublicID, path
		r.path = EndpointGeminiUploadEnvFiles + "/" + env.UpstreamID + "/files/" + path
		r.copyQuery("extract", "overwrite")
	}
	r.forward(func(resp *http.Response) {
		target, err := h.geminiCompatService.ValidateGeminiUpstreamUploadURL(r.account, resp.Header.Get("X-Goog-Upload-Url"))
		if err != nil {
			googleError(c, 502, "Invalid upstream upload URL")
			return
		}
		session.UpstreamUploadURL, session.AccountID = target, r.account.ID
		if err := h.geminiResources.CreateUploadSession(c.Request.Context(), session); err != nil {
			r.resourceError(err)
			return
		}
		c.Header("X-Goog-Upload-Url", service.ResolveGatewayPublicOrigin(c)+"/upload/v1beta/sessions/"+session.SessionToken)
		c.Status(resp.StatusCode)
	})
}

func (r *geminiAPIRequest) finishUpload(session *service.GeminiUploadSession, resp *http.Response, command string) {
	c := r.c
	status := strings.ToLower(resp.Header.Get("X-Goog-Upload-Status"))
	final := status == "final" || strings.Contains(command, "finalize") && status != "active" && resp.StatusCode != 308
	cancelled := command == "cancel" || status == "cancelled" || status == "canceled"
	if !final && !cancelled {
		c.Status(resp.StatusCode)
		return
	}
	data, ok := r.readResponse(resp)
	if !ok {
		return
	}
	if final && !cancelled {
		var err error
		if session.ResourceType == service.GeminiUploadSessionTypeEnvironmentFile {
			data, err = rewriteEnvironmentFiles(data, session.EnvironmentPublicID)
		} else {
			data, err = r.fileResponse(data, nil)
		}
		if err != nil {
			r.resourceError(err)
			return
		}
	}
	if err := r.h.geminiResources.DeleteUploadSession(c.Request.Context(), session.SessionToken); err != nil {
		r.log.Warn("gemini.upload_session_cleanup_failed", zap.Error(err))
	}
	c.Data(resp.StatusCode, "application/json", data)
}

// GeminiFiles exposes owner-scoped Files, GeneratedFiles, downloads and registration.
func (h *GatewayHandler) GeminiFiles(c *gin.Context) {
	r := h.geminiAPIRequest(c)
	if r == nil {
		return
	}
	if c.Request.Method == http.MethodPost {
		if c.Request.URL.Path != EndpointGeminiFiles+":register" {
			googleError(c, 404, "Unknown file action")
			return
		}
		if !r.readJSON() {
			return
		}
		r.path = EndpointGeminiFiles + ":register"
		r.forward(r.registerFiles)
		return
	}
	kind, collection := service.GeminiResourceTypeFile, EndpointGeminiFiles
	if strings.HasPrefix(c.FullPath(), EndpointGeminiGeneratedFiles) {
		kind, collection = service.GeminiResourceTypeGeneratedFile, EndpointGeminiGeneratedFiles
	}
	if c.Param("id") == "" {
		r.listResources(kind)
		return
	}
	id, action, hasAction := strings.Cut(c.Param("id"), ":")
	if hasAction && (action != "download" || c.Request.Method != http.MethodGet) {
		googleError(c, 404, "Unknown file action")
		return
	}
	record := r.resolve(kind, id)
	if record == nil {
		return
	}
	r.path = collection + "/" + record.UpstreamID
	if hasAction {
		r.path += ":download"
	}
	media := hasAction || c.Query("alt") == "media"
	if media {
		if strings.HasPrefix(record.UpstreamURI, "https://generativelanguage.googleapis.com/download/v1beta/") {
			r.path = "/download" + r.path
		}
		r.query.Set("alt", "media")
	}
	r.forward(func(resp *http.Response) {
		if c.Request.Method == http.MethodDelete {
			if err := h.geminiResources.Forget(c.Request.Context(), record); err != nil {
				r.resourceError(err)
				return
			}
			// gemini-api decodes successful deletes as a Google Empty response.
			c.JSON(http.StatusOK, gin.H{})
			return
		}
		if media {
			r.download(resp)
			return
		}
		data, ok := r.readResponse(resp)
		if !ok {
			return
		}
		var err error
		if kind == service.GeminiResourceTypeGeneratedFile {
			data, err = sjson.SetBytes(data, "name", "generatedFiles/"+record.PublicID)
		} else {
			data, err = r.fileResponse(data, record)
		}
		if err != nil {
			r.resourceError(err)
			return
		}
		c.Data(resp.StatusCode, "application/json", data)
	})
}

func (r *geminiAPIRequest) download(resp *http.Response) {
	c := r.c
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := resp.Header.Get(name); v != "" {
			c.Header(name, v)
		}
	}
	c.Header("Content-Disposition", "attachment")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Status(resp.StatusCode)
	if _, err := io.Copy(c.Writer, resp.Body); err != nil && c.Request.Context().Err() == nil {
		r.log.Warn("gemini.download_failed", zap.Error(err))
	}
}

func (r *geminiAPIRequest) registerFiles(resp *http.Response) {
	data, ok := r.readResponse(resp)
	if !ok {
		return
	}
	files := gjson.GetBytes(data, "files")
	if !files.IsArray() {
		googleError(r.c, 502, "Invalid file registration response")
		return
	}
	results := make([]json.RawMessage, 0)
	for _, file := range files.Array() {
		out, err := r.fileResponse([]byte(file.Raw), nil)
		if err != nil {
			r.resourceError(err)
			return
		}
		results = append(results, out)
	}
	r.c.JSON(resp.StatusCode, gin.H{"files": results})
}

func (r *geminiAPIRequest) fileResponse(data []byte, record *service.GeminiAPIResource) ([]byte, error) {
	file := gjson.ParseBytes(data)
	if nested := file.Get("file"); nested.IsObject() {
		file = nested
	}
	id, ok := service.NormalizeGeminiFileID(file.Get("name").String())
	if !ok || record != nil && record.UpstreamID != id {
		return nil, errors.New("invalid upstream file name")
	}
	if record == nil {
		expiry := time.Now().Add(48 * time.Hour)
		if t, err := time.Parse(time.RFC3339Nano, file.Get("expirationTime").String()); err == nil {
			expiry = t
		}
		uri := file.Get("uri").String()
		if uri == "" {
			uri = "https://generativelanguage.googleapis.com/v1beta/files/" + id
		}
		var err error
		record, err = r.ensureBinding(service.GeminiResourceTypeFile, id, uri, &expiry)
		if err != nil {
			return nil, err
		}
	}
	out := service.RewriteGeminiFileObjectJSON(data, record.PublicID, service.ResolveGatewayPublicOrigin(r.c))
	object := gjson.ParseBytes(out)
	if nested := object.Get("file"); nested.IsObject() {
		object = nested
	}
	if err := r.saveSummary(record, object); err != nil {
		return nil, err
	}
	return out, nil
}

func (h *GatewayHandler) GeminiEnvironmentFiles(c *gin.Context) {
	r := h.geminiAPIRequest(c)
	if r == nil {
		return
	}
	env := r.resolve(service.GeminiResourceTypeEnvironment, c.Param("id"))
	if env == nil {
		return
	}
	r.path = EndpointGeminiEnvironments + "/" + env.UpstreamID + "/files"
	path := strings.TrimPrefix(c.Param("filePath"), "/")
	if path != "" {
		if !service.IsSafeGeminiRelativeFilePath(path) {
			googleError(c, 400, "Invalid environment file path")
			return
		}
		r.path += "/" + path
	}
	r.copyQuery("page_size", "page_token", "recursive", "alt")
	r.forward(func(resp *http.Response) {
		if c.Query("alt") == "media" {
			r.download(resp)
			return
		}
		data, ok := r.readResponse(resp)
		if !ok {
			return
		}
		data, err := rewriteEnvironmentFiles(data, env.PublicID)
		if err != nil {
			r.resourceError(err)
			return
		}
		c.Data(resp.StatusCode, "application/json", data)
	})
}

func rewriteEnvironmentFiles(data []byte, id string) ([]byte, error) {
	if len(data) == 0 {
		return data, nil
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	rewrite := func(obj map[string]any) {
		if name, ok := obj["name"].(string); ok && strings.HasPrefix(name, "environments/") {
			if _, path, found := strings.Cut(name, "/files/"); found {
				obj["name"] = "environments/" + id + "/files/" + path
			}
		}
		if _, ok := obj["environment_id"]; ok {
			obj["environment_id"] = id
		}
	}
	rewrite(doc)
	file, _ := doc["file"].(map[string]any)
	rewrite(file)
	files, _ := doc["files"].([]any)
	for _, item := range files {
		obj, _ := item.(map[string]any)
		rewrite(obj)
	}
	return json.Marshal(doc)
}
