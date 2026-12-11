package server

import (
	"net/http"

	"github.com/Autumn-27/artex/listener"
)

func (s *Server) listenerAuthToken(w http.ResponseWriter, r *http.Request) {
	if s.listeners == nil {
		writeErr(w, 503, "回连接收器未初始化")
		return
	}
	name := r.PathValue("name")
	var req struct {
		Token string `json:"token"`
		Clear bool   `json:"clear"`
	}
	_ = decode(r, &req)
	token := req.Token
	if req.Clear {
		token = ""
	} else if token == "" {
		token = listener.RandomToken()
	}
	if err := s.listeners.SetAuthToken(name, token); err != nil {
		writeErr(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"name": name, "token": token, "auth_required": token != ""})
}
