package controller

import (
	"fmt"
	"github.com/gin-gonic/gin"
	"strconv"
	"x-ui/database/model"
	"x-ui/logger"
	"x-ui/web/global"
	"x-ui/web/service"
	"x-ui/web/session"
)

type InboundController struct {
	inboundService service.InboundService
	xrayService    service.XrayService
}

func NewInboundController(g *gin.RouterGroup) *InboundController {
	a := &InboundController{}
	a.initRouter(g)
	a.startTask()
	return a
}

func (a *InboundController) initRouter(g *gin.RouterGroup) {
	g = g.Group("/inbound")

	g.POST("/list", a.getInbounds)
	g.POST("/add", a.addInbound)
	g.POST("/del/:id", a.delInbound)
	g.POST("/update/:id", a.updateInbound)

	g.POST("/clientIps/:email", a.getClientIps)
	g.POST("/resetClientTraffic/:email", a.resetClientTraffic)

}

func (a *InboundController) startTask() {
	webServer := global.GetWebServer()
	c := webServer.GetCron()
	c.AddFunc("@every 10s", func() {
		if a.xrayService.IsNeedRestartAndSetFalse() {
			err := a.xrayService.RestartXray(false)
			if err != nil {
				a.xrayService.SetToNeedRestart()
				logger.Error("restart xray failed:", err)
			}
		}
	})
}

func (a *InboundController) getInbounds(c *gin.Context) {
	user := session.GetLoginUser(c)
	inbounds, err := a.inboundService.GetInbounds(user.Id)
	if err != nil {
		jsonMsg(c, I18n(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	jsonObj(c, inbounds, nil)
}
func (a *InboundController) getInbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18n(c, "get"), err)
		return
	}
	inbound, err := a.inboundService.GetInbound(session.GetLoginUser(c).Id, id)
	if err != nil {
		jsonMsg(c, I18n(c, "pages.inbounds.toasts.obtain"), err)
		return
	}
	jsonObj(c, inbound, nil)
}

func (a *InboundController) addInbound(c *gin.Context) {
	inbound := &model.Inbound{}
	err := c.ShouldBind(inbound)
	if err != nil {
		jsonMsg(c, I18n(c, "pages.inbounds.addTo"), err)
		return
	}
	user := session.GetLoginUser(c)
	inbound.UserId = user.Id
	inbound.Enable = true
	inbound.Tag = fmt.Sprintf("inbound-%v", inbound.Port)
	inbound, err = a.inboundService.AddInbound(inbound)
	jsonMsgObj(c, I18n(c, "pages.inbounds.addTo"), inbound, err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}

func (a *InboundController) delInbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18n(c, "delete"), err)
		return
	}
	var confirm struct {
		Version string `json:"version" form:"version"`
		Confirm int    `json:"confirmId" form:"confirmId"`
	}
	if c.ShouldBind(&confirm) != nil || confirm.Confirm != id {
		clientFail(c, 400, "confirm_delete")
		return
	}
	err = a.inboundService.DelInbound(session.GetLoginUser(c).Id, id, confirm.Version)
	if err == service.StaleInbound {
		clientFail(c, 409, "stale_inbound")
		return
	}
	jsonMsgObj(c, I18n(c, "delete"), id, err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}

func (a *InboundController) updateInbound(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		jsonMsg(c, I18n(c, "pages.inbounds.revise"), err)
		return
	}
	if !completeReplacement(c) {
		clientFail(c, 400, "incomplete_inbound")
		return
	}
	inbound := &model.Inbound{
		Id: id,
	}
	err = c.ShouldBind(inbound)
	if err != nil {
		jsonMsg(c, I18n(c, "pages.inbounds.revise"), err)
		return
	}
	inbound.Id = id
	inbound.UserId = session.GetLoginUser(c).Id
	inbound, err = a.inboundService.UpdateInbound(inbound)
	if err == service.StaleInbound {
		clientFail(c, 409, "stale_inbound")
		return
	}
	if err != nil {
		clientFail(c, 400, "unsafe_replacement")
		return
	}
	jsonMsgObj(c, I18n(c, "pages.inbounds.revise"), inbound, err)
	if err == nil {
		a.xrayService.SetToNeedRestart()
	}
}
func (a *InboundController) getClientIps(c *gin.Context) {
	if !a.inboundService.OwnsClient(session.GetLoginUser(c).Id, c.Param("email")) {
		pureJsonMsg(c, false, "Client not found")
		return
	}
	ips, err := a.xrayService.ActiveIPs(c.Param("email"))
	if err != nil {
		jsonMsg(c, "Read active IPs", err)
		return
	}
	if ips == nil {
		ips = []string{}
	}
	jsonObj(c, ips, nil)
}
func (a *InboundController) resetClientTraffic(c *gin.Context) {
	email := c.Param("email")

	var request struct {
		Version string `form:"version" json:"version"`
	}
	if c.ShouldBind(&request) != nil || request.Version == "" {
		clientFail(c, 400, "incomplete_inbound")
		return
	}
	next, err := a.inboundService.ResetClientTraffic(session.GetLoginUser(c).Id, email, request.Version)
	if err == service.StaleInbound {
		clientFail(c, 409, "stale_inbound")
		return
	}
	if err != nil {
		jsonMsg(c, "Reset client traffic", err)
		return
	}
	a.xrayService.SyncClients()
	jsonObj(c, gin.H{"version": next}, nil)
}
