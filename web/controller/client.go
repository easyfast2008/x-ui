package controller

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"unicode/utf8"
	"x-ui/logger"
	"x-ui/util/json_util"
	"x-ui/web/service"
	"x-ui/web/session"

	"github.com/gin-gonic/gin"
)

var actions = []string{"lookup", "create", "update", "renew", "disable", "enable", "reset-traffic", "operation", "delete", "restore", "disconnect", "history", "sessions"}

func clientFail(c *gin.Context, status int, code string) {
	c.AbortWithStatusJSON(status, gin.H{"success": false, "msg": code, "code": code, "obj": nil})
}

func clientRoutes(g *gin.RouterGroup) {
	v1 := g.Group("/xui/API/v1")
	v1.Use(func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if !session.IsLogin(c) {
			clientFail(c, 401, "login_required")
			return
		}
		c.Next()
	})
	v1.GET("/system/health", func(c *gin.Context) {
		var core service.XrayService
		jsonObj(c, gin.H{"running": core.IsXrayRunning(), "coreVersion": core.GetXrayVersion(), "pending": core.Pending()}, nil)
	})
	v1.GET("/capabilities", func(c *gin.Context) {
		jsonObj(c, gin.H{"version": 1, "revision": 3, "clientActions": actions, "protocols": []string{"vmess", "vless"}, "receiptDays": 30}, nil)
	})
	for _, name := range actions {
		action := name
		v1.POST("/inbounds/:id/clients/"+action, func(c *gin.Context) { clientAction(c, action) })
	}
}

func clientAction(c *gin.Context, action string) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		clientFail(c, 400, "invalid_inbound")
		return
	}
	if c.ContentType() != "application/json" {
		clientFail(c, 415, "json_required")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 8192))
	if err != nil {
		clientFail(c, 413, "body_too_large")
		return
	}
	var request service.ClientRequest
	fields, err := json_util.Object(body)
	if err != nil || !utf8.Valid(body) || json.Unmarshal(body, &request) != nil {
		clientFail(c, 400, "invalid_request")
		return
	}
	for key, value := range fields {
		allowed := false
		switch key {
		case "id", "email":
			allowed = true
		case "expectedVersion":
			allowed = action != "create" && action != "lookup" && action != "operation" && action != "sessions" && action != "history"
		case "requestId":
			allowed = action != "lookup" && action != "sessions" && action != "history"
		case "limitIp", "totalGB", "expiryTime":
			allowed = action == "update" || action == "create" || action == "renew"
		case "resetTraffic":
			allowed = action == "renew"
		}
		if !allowed || string(value) == "null" {
			clientFail(c, 400, "invalid_request")
			return
		}
	}
	var serviceLayer service.InboundService
	result, err := serviceLayer.Client(session.GetLoginUser(c).Id, id, action, request)
	if err != nil {
		var rejected *service.ClientError
		if errors.As(err, &rejected) {
			clientFail(c, rejected.Status, rejected.Code)
			return
		}
		logger.Errorf("client %s transaction failed for inbound %d (%T)", action, id, err)
		clientFail(c, 500, "transaction_failed")
		return
	}
	jsonObj(c, result, nil)
}
