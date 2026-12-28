package handler

import "github.com/multica-ai/multica/server/internal/service"

func (h *Handler) progressInquiry() *service.ProgressInquiry {
	if h.ProgressInquiry != nil {
		return h.ProgressInquiry
	}
	return &service.ProgressInquiry{Queries: h.Queries, DB: h.DB, Chat: h.OrgDispatchService}
}
