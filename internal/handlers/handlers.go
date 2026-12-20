// Package handlers is the thin web layer: read the request, call the service, write JSON.
package handlers

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"

	"Stocky/internal/models"
	"Stocky/internal/pricing"
	"Stocky/internal/service"
)

type Handler struct {
	svc    *service.Service
	prices *pricing.Service
	log    *logrus.Logger
}

// NewRouter creates the Gin router and lists every URL the API answers.
func NewRouter(svc *service.Service, prices *pricing.Service, log *logrus.Logger) *gin.Engine {
	h := &Handler{svc: svc, prices: prices, log: log}
	r := gin.New()
	r.Use(gin.Recovery(), requestLogger(log)) // Recovery keeps the server alive if a handler panics

	r.GET("/health", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })

	r.POST("/reward", h.createReward)
	r.POST("/reward/:eventId/reverse", h.reverseReward)
	r.GET("/today-stocks/:userId", h.todayStocks)
	r.GET("/historical-inr/:userId", h.historical)
	r.GET("/stats/:userId", h.stats)
	r.GET("/portfolio/:userId", h.portfolio)

	// Internal tools for operators. There's no login on these in this assignment,
	// in real life they'd sit behind authentication.
	admin := r.Group("/admin")
	admin.POST("/prices/refresh", h.refreshPrices)
	admin.POST("/corporate-actions", h.corporateAction)
	admin.GET("/ledger/:eventId", h.ledgerForEvent)
	admin.GET("/ledger-summary", h.ledgerSummary)
	return r
}

// requestLogger writes one log line per request: method, path, status and how long it took.
func requestLogger(log *logrus.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		log.WithFields(logrus.Fields{
			"method": c.Request.Method, "path": c.Request.URL.Path, "status": c.Writer.Status(),
			"latency_ms": time.Since(start).Milliseconds(), "ip": c.ClientIP(),
		}).Info("request")
	}
}

// errBody is the shape of every error we return: {"error": {"code": "...", "message": "..."}}
type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// fail turns an error into a response. Errors we created on purpose carry a status and code.
// Anything else is a bug or an outage: we log the details and tell the client only "internal".
func (h *Handler) fail(c *gin.Context, err error) {
	var known *service.Error
	var body errBody
	status := http.StatusInternalServerError
	if errors.As(err, &known) {
		status, body.Error.Code, body.Error.Message = known.Status, known.Code, known.Msg
	} else {
		h.log.WithError(err).Error("unexpected error")
		body.Error.Code, body.Error.Message = "INTERNAL", "something went wrong on our side"
	}
	c.AbortWithStatusJSON(status, body)
}

// badRequest is for JSON we couldn't even read.
func (h *Handler) badRequest(c *gin.Context, err error) {
	var body errBody
	body.Error.Code, body.Error.Message = "BAD_REQUEST", err.Error()
	c.AbortWithStatusJSON(http.StatusBadRequest, body)
}

func (h *Handler) createReward(c *gin.Context) {
	var req models.RewardRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.badRequest(c, err)
		return
	}
	// clients may send the idempotency key as a header instead of in the body
	if req.EventID == "" {
		req.EventID = strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	}
	event, duplicate, err := h.svc.CreateReward(c.Request.Context(), req)
	if err != nil {
		h.fail(c, err)
		return
	}
	status := http.StatusCreated // 201 for something new
	if duplicate {
		status = http.StatusOK // 200 for "we already did this one"
	}
	c.JSON(status, models.RewardResponse{Duplicate: duplicate, Event: *event})
}

func (h *Handler) reverseReward(c *gin.Context) {
	var req models.ReverseRequest
	// an empty body is fine here: it just means "refund everything that's left"
	if err := c.ShouldBindJSON(&req); err != nil && err.Error() != "EOF" {
		h.badRequest(c, err)
		return
	}
	if req.AdjustmentID == "" {
		req.AdjustmentID = strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	}
	event, duplicate, err := h.svc.ReverseReward(c.Request.Context(), c.Param("eventId"), req)
	if err != nil {
		h.fail(c, err)
		return
	}
	status := http.StatusCreated
	if duplicate {
		status = http.StatusOK
	}
	c.JSON(status, models.RewardResponse{Duplicate: duplicate, Event: *event})
}

func (h *Handler) todayStocks(c *gin.Context) {
	out, err := h.svc.TodayStocks(c.Request.Context(), c.Param("userId"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (h *Handler) historical(c *gin.Context) {
	out, err := h.svc.Historical(c.Request.Context(), c.Param("userId"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (h *Handler) stats(c *gin.Context) {
	out, err := h.svc.Stats(c.Request.Context(), c.Param("userId"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (h *Handler) portfolio(c *gin.Context) {
	out, err := h.svc.Portfolio(c.Request.Context(), c.Param("userId"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, out)
}

func (h *Handler) refreshPrices(c *gin.Context) {
	ok, failed := h.prices.RefreshAll(c.Request.Context())
	c.JSON(http.StatusOK, gin.H{"refreshed": ok, "failed": failed})
}

func (h *Handler) ledgerForEvent(c *gin.Context) {
	out, err := h.svc.LedgerForEvent(c.Request.Context(), c.Param("eventId"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"event_id": c.Param("eventId"), "transactions": out})
}

func (h *Handler) ledgerSummary(c *gin.Context) {
	out, err := h.svc.LedgerSummary(c.Request.Context())
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"accounts": out})
}

func (h *Handler) corporateAction(c *gin.Context) {
	var req models.CorporateActionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		h.badRequest(c, err)
		return
	}
	out, err := h.svc.ApplyCorporateAction(c.Request.Context(), req)
	if err != nil {
		h.fail(c, err)
		return
	}
	status := http.StatusCreated
	if out.Duplicate {
		status = http.StatusOK // we'd already done this one
	}
	c.JSON(status, out)
}
