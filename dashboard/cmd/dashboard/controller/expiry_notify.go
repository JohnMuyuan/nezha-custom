package controller

import (
	"errors"

	"github.com/gin-gonic/gin"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

// GET /api/v1/expiry-notify/config
func getExpiryNotifyConfig(c *gin.Context) (model.ExpiryNotifyConfigView, error) {
	if singleton.ExpiryNotifyShared == nil {
		return model.ExpiryNotifyConfigView{}, errors.New("到期提醒服务尚未初始化")
	}
	return singleton.ExpiryNotifyShared.BuildView(), nil
}

// PUT /api/v1/expiry-notify/config
func updateExpiryNotifyConfig(c *gin.Context) (model.ExpiryNotifyConfigView, error) {
	if singleton.ExpiryNotifyShared == nil {
		return model.ExpiryNotifyConfigView{}, errors.New("到期提醒服务尚未初始化")
	}
	var form model.ExpiryNotifyConfigUpdateForm
	if err := c.ShouldBindJSON(&form); err != nil {
		return model.ExpiryNotifyConfigView{}, err
	}
	return singleton.ExpiryNotifyShared.UpdateConfig(form)
}

// POST /api/v1/expiry-notify/test-email
func testExpiryNotifyEmail(c *gin.Context) (any, error) {
	if singleton.ExpiryNotifyShared == nil {
		return nil, errors.New("到期提醒服务尚未初始化")
	}
	var form model.ExpiryNotifyConfigUpdateForm
	var formPtr *model.ExpiryNotifyConfigUpdateForm
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&form); err != nil {
			return nil, err
		}
		formPtr = &form
	}
	matched, msg, err := singleton.ExpiryNotifyShared.TestEmailChannel(c.Request.Context(), formPtr)
	if err != nil {
		return nil, err
	}
	return gin.H{"matched": matched, "message": msg}, nil
}

// POST /api/v1/expiry-notify/test-telegram
func testExpiryNotifyTelegram(c *gin.Context) (any, error) {
	if singleton.ExpiryNotifyShared == nil {
		return nil, errors.New("到期提醒服务尚未初始化")
	}
	var form model.ExpiryNotifyConfigUpdateForm
	var formPtr *model.ExpiryNotifyConfigUpdateForm
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&form); err != nil {
			return nil, err
		}
		formPtr = &form
	}
	matched, msg, err := singleton.ExpiryNotifyShared.TestTelegramChannel(c.Request.Context(), formPtr)
	if err != nil {
		return nil, err
	}
	return gin.H{"matched": matched, "message": msg}, nil
}

// POST /api/v1/expiry-notify/send-now
func sendExpiryNotifyNow(c *gin.Context) (any, error) {
	if singleton.ExpiryNotifyShared == nil {
		return nil, errors.New("到期提醒服务尚未初始化")
	}
	matched, msg, err := singleton.ExpiryNotifyShared.DispatchAggregatedReminder(c.Request.Context(), "manual", true, "")
	if err != nil {
		return nil, err
	}
	return gin.H{"matched": matched, "message": msg}, nil
}
