package controller

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/austiecodes/solax/internal/server/middleware"
	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/internal/server/service"
	"github.com/austiecodes/solax/pkg/ir"
	"github.com/austiecodes/solax/pkg/protocol"
)

func ListSuperChats(c *gin.Context) {
	chats, busy, err := service.SuperChats(c.Request.Context(), middleware.Actor(c))
	if err != nil {
		reply(c, http.StatusOK, nil, err)
		return
	}
	out := make([]protocol.Chat, len(chats))
	for i, ch := range chats {
		out[i] = model.WireChat(ch, busy[i])
	}
	reply(c, http.StatusOK, out, nil)
}

func CreateSuperChat(c *gin.Context) {
	var r protocol.CreateChatRequest
	if c.Request.ContentLength > 0 && !bind(c, &r) {
		return
	}
	ch, err := service.CreateChat(c.Request.Context(), middleware.Actor(c), r.Title)
	reply(c, http.StatusCreated, model.WireChat(ch, false), err)
}

func ListSuperMessages(c *gin.Context) {
	var q protocol.SuperMessagesQuery
	if !bindQuery(c, &q) {
		return
	}
	ms, err := service.SuperMessages(c.Request.Context(), middleware.Actor(c), model.ID(q.ChatID), q.Since, q.Limit)
	reply(c, http.StatusOK, mapAll(ms, model.WireMessage), err)
}

func SendToSuper(c *gin.Context) {
	var r protocol.TextRequest
	if !bind(c, &r) {
		return
	}
	m, err := service.SendToSuperChat(c.Request.Context(), middleware.Actor(c), model.ID(r.ChatID), r.Text, ir.InputMode(r.Mode))
	reply(c, http.StatusCreated, model.WireMessage(m), err)
}

func InterruptSuper(c *gin.Context) {
	err := service.InterruptSuperChat(c.Request.Context(), middleware.Actor(c), model.ID(c.Query("chat_id")))
	reply(c, http.StatusNoContent, nil, err)
}

func SuperReply(c *gin.Context) {
	var r protocol.TextRequest
	if !bind(c, &r) {
		return
	}
	m, err := service.SuperReply(c.Request.Context(), middleware.Actor(c), r.Text)
	reply(c, http.StatusCreated, model.WireMessage(m), err)
}
