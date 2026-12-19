package server

import (
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"

	"github.com/LubyRuffy/eino-swarm/internal/remote"
	"github.com/gin-gonic/gin"
)

// SetAccountListener is called before Serve. It does not open a separate port.
func (s *Server) SetAccountListener(addr net.Addr) {
	if one := s.remote.One(); one != nil && (s.opts.Mode == ModeDesktop || s.opts.Mode == ModeEngine) {
		one.EnableDesktopGateway(s.opts.OpenURL, s.opts.Version)
		one.BindListener(addr)
	}
}

func oneLocal(r *http.Request, o *remote.OneAccount) bool {
	if o == nil || r.Host == "" || r.Host != o.LocalAddress() {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || host != "127.0.0.1" {
		return false
	}
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Real-Ip"} {
		if len(r.Header.Values(name)) != 0 {
			return false
		}
	}
	return true
}

func onePrivate(c *gin.Context, o *remote.OneAccount) bool {
	c.Header("Cache-Control", "no-store")
	if !oneLocal(c.Request, o) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"code": "one_desktop_required", "error": "Use the local desktop listener."})
		return false
	}
	return true
}

func writeOneFailure(c *gin.Context, f *remote.OneFailure) {
	if f.RetryAfter > 0 {
		c.Header("Retry-After", strconv.Itoa(f.RetryAfter))
	}
	c.JSON(f.Status, gin.H{"error": f.Message, "code": f.Code})
}

func (s *Server) oneCallback(c *gin.Context) {
	o := s.remote.One()
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
	const failed = "登录未完成，请返回 FOFA One 重新登录。"
	if !oneLocal(c.Request, o) {
		c.String(http.StatusForbidden, failed)
		return
	}
	q, err := url.ParseQuery(c.Request.URL.RawQuery)
	if err != nil || len(q) != 2 || len(q["state"]) != 1 || len(q["code"]) != 1 || c.Request.ContentLength != 0 {
		c.String(http.StatusBadRequest, failed)
		return
	}
	if f := o.Complete(c.Request.Context(), q.Get("state"), q.Get("code")); f != nil {
		c.String(f.Status, failed)
		return
	}
	c.String(http.StatusOK, "登录成功，请返回 FOFA One。现在可以关闭本页面。")
}

func (s *Server) oneBegin(c *gin.Context, o *remote.OneAccount, retry, openBrowser, newDevice bool) {
	if !onePrivate(c, o) {
		return
	}
	if newDevice || !openBrowser {
		badRequest(c, "desktop sign-in requires open_browser and no device request")
		return
	}
	if f := o.Begin(retry, s.opts.OpenURL); f != nil {
		writeOneFailure(c, f)
		return
	}
	c.JSON(http.StatusAccepted, s.remote.Status())
}

func (s *Server) oneReadRequest(c *gin.Context, target any) *remote.OneAccount {
	o := s.remote.One()
	if !onePrivate(c, o) {
		return nil
	}
	media, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 2048))
	d.DisallowUnknownFields()
	if err != nil || media != "application/json" || c.Request.URL.RawQuery != "" || d.Decode(target) != nil || d.Decode(new(any)) != io.EOF {
		badRequest(c, "invalid desktop request")
		return nil
	}
	return o
}

func (s *Server) postOneCode(c *gin.Context) {
	var req struct {
		remote.OnePhone
		Revision string `json:"session_revision"`
	}
	o := s.oneReadRequest(c, &req)
	if o == nil {
		return
	}
	result, f := o.SendCode(c.Request.Context(), req.Revision, req.OnePhone)
	if f != nil {
		writeOneFailure(c, f)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *Server) postOneVerify(c *gin.Context) {
	var req struct {
		remote.OneVerification
		Revision string `json:"session_revision"`
	}
	o := s.oneReadRequest(c, &req)
	if o == nil {
		return
	}
	result, f := o.Verify(c.Request.Context(), req.Revision, req.OneVerification)
	if f != nil {
		writeOneFailure(c, f)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *Server) retryOneModels(c *gin.Context) {
	var req struct {
		Revision string `json:"session_revision"`
	}
	o := s.oneReadRequest(c, &req)
	if o == nil {
		return
	}
	if f := o.RetryModels(c.Request.Context(), req.Revision); f != nil {
		writeOneFailure(c, f)
		return
	}
	c.JSON(http.StatusAccepted, s.remote.Status())
}
