// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/mattermost/mattermost-plugin-agents/v2/accesscontrol"
	"github.com/mattermost/mattermost-plugin-agents/v2/agents"
	"github.com/mattermost/mattermost-plugin-agents/v2/autoreply"
	"github.com/mattermost/mattermost-plugin-agents/v2/conversation"
	"github.com/mattermost/mattermost-plugin-agents/v2/enterprise"
	"github.com/mattermost/mattermost-plugin-agents/v2/skills"
	"github.com/mattermost/mattermost-plugin-agents/v2/store"
	"github.com/mattermost/mattermost/server/public/model"
)

// DomainErrorStatus is the HTTP status of an error from the domain services.
// REST handlers answer with it, and the in-process MCP tools record it in
// their audit records, so both adapters classify every domain error the same.
func DomainErrorStatus(err error) int {
	if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
		return http.StatusForbidden
	}
	switch {
	case errors.Is(err, agents.ErrValidation),
		errors.Is(err, skills.ErrValidation),
		errors.Is(err, autoreply.ErrValidation),
		errors.Is(err, autoreply.ErrUnsupportedChannel),
		errors.Is(err, conversation.ErrInvalidTitle),
		errors.Is(err, accesscontrol.ErrABACUnavailable):
		return http.StatusBadRequest
	case errors.Is(err, agents.ErrForbidden),
		errors.Is(err, skills.ErrForbidden),
		errors.Is(err, autoreply.ErrForbidden),
		errors.Is(err, conversation.ErrForbidden),
		errors.Is(err, accesscontrol.ErrAccessDenied):
		return http.StatusForbidden
	case errors.Is(err, agents.ErrNotFound),
		errors.Is(err, agents.ErrVersionNotFound),
		errors.Is(err, skills.ErrNotFound),
		errors.Is(err, autoreply.ErrChannelNotFound),
		errors.Is(err, store.ErrConversationNotFound),
		errors.Is(err, accesscontrol.ErrPolicyNotFound):
		return http.StatusNotFound
	case errors.Is(err, agents.ErrConflict),
		errors.Is(err, agents.ErrUsernameTaken),
		errors.Is(err, agents.ErrUsernameHeldByDeactivatedBot),
		errors.Is(err, skills.ErrStaleUpdate),
		errors.Is(err, autoreply.ErrAmbientDisabled):
		return http.StatusConflict
	}
	if appErr, ok := errors.AsType[*model.AppError](err); ok && appErr.StatusCode >= http.StatusBadRequest && appErr.StatusCode < http.StatusInternalServerError {
		return appErr.StatusCode
	}
	return http.StatusInternalServerError
}

// abortDomainError answers a REST request a domain service refused: a license
// error with the license-required body the webapp reads, any other error with
// DomainErrorStatus.
func abortDomainError(c *gin.Context, err error) {
	if _, ok := errors.AsType[*enterprise.LicenseError](err); ok {
		abortNotLicensed(c, err)
		return
	}
	c.AbortWithError(DomainErrorStatus(err), err)
}
