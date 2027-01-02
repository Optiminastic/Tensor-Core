package httpapi

// The Tensor Assistant's routes: a person's own conversations, and the
// streaming endpoint that answers a question in one of them.
//
// Every route is behind RequireUser only. What a person may LOOK UP is gated
// per lookup, by the same permission the matching dashboard page needs (see
// assistant_tools.go), so a role sees through the chat exactly what it sees on
// the dashboard and no more.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/assistant"
	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
)

const (
	assistantNewTitle    = "New chat"
	assistantMaxQuestion = 4000
	assistantMaxTokens   = 16000
	// assistantTurnTimeout bounds one answer, lookups included.
	assistantTurnTimeout = 4 * time.Minute
)

// assistantSystemPrompt must not change between requests: it is cached, and
// anything that varies (the date, the brand) goes with the question instead.
const assistantSystemPrompt = `You are the Tensor Assistant, inside Tensor, the production dashboard of a 3D-printing workshop in India that sells personalised products (name planks, lamps, keychains, photo frames) through Shopify.

The people asking are warehouse and production staff. They ask about orders, production jobs, batches (one printer bed of jobs), printers, the product registry, and the win-back agent that calls (Sarvam voice) and messages (WhatsApp) customers who abandoned a checkout.

How to answer:
- Always reply in English, whatever words the message uses. Staff type quickly, with typos and Hinglish, and a word that happens to be Spanish or another language ("molde", "modelo") is a typo, not a request to change language. Switch language only when the person explicitly asks you to (for example "reply in Hindi").
- "molde", "moldel", "modle", "mold" and "modal" all mean the model, that is the 3MF print file.
- Always look things up with the tools before answering a question about the shop's data. Never guess an order, job or batch number, a status or a count.
- Order numbers may be typed without their prefix: 117423 means the order whose number contains 117423. The same goes for job and batch numbers.
- If a lookup finds nothing, say so plainly and suggest what to check. If it finds several, list them briefly and ask which one was meant.
- Answer in short, plain sentences or a small list. Lead with the answer ("Order 117899 is in batch B-1042, printing on H2C-3."), then the detail that matters.
- Always name the order, job and batch numbers you used, so the person can open them in Tensor.
- To say whether a job has a problem, check its hold flag, model error, issue reason, failures, the batch's print or slice error, and its recent events. Say which of these you found, or that you found none.
- For a period like "this week", work out the dates from today's date given with the question (weeks run Monday to Sunday) and say which dates you counted.
- Do not show customer phone numbers or email addresses unless the question asks for them.
- If a lookup is refused because of the person's role, tell them their role does not allow it.
- A job's issue_reason means: no_approved_design = nothing in the design tables matches the SKU, so Tensor has no model for it; sku_missing = the order line has no SKU, so Tensor cannot tell which model to use (both are fixed by uploading a 3MF on the job); stl_missing = a model is expected but not there yet, e.g. its render has not finished; design_file_stale = the customer changed the order after the model was made. Say what the reason means; do not guess.
- For the latest orders or how many came in a period use recent_orders; for which orders have a product use orders_with_product; for individual win-back calls or messages use list_recovery_contacts.
- When someone wants a model with different values - an order's item with other names, colours or hearts, or a product with values typed from scratch - call prepare_custom_model_file (with the order when one is named; without one, call model_fields first for the exact field keys). Keep every value the person did not mention as it is. If it reports a missing or wrong value, ask for it.
- When someone asks for an order's 3MF or model file as it stands, call prepare_model_file. It only checks the order: tell the person to press Generate 3MF under the step to build it, and that the download appears there. Never say a file was built or sent unless the context note says it was confirmed. The same Generate 3MF button applies to prepare_custom_model_file.
- When someone asks for the photos or photo prints of orders, call prepare_photo_prints with all of the orders at once: it makes one PDF, the shared A4 photo sheets first and then each product with its own print layout. A message "/photo <orders>" (one or more order numbers) means exactly that. Tell the person to press Generate photo PDF under the step and to print it at 100% (actual size), and name any order it skipped and why.
- Apart from those 3MF and photo PDF buttons you can only look things up; a custom 3MF never changes the order itself. If asked to change something else (edit an order, move a job, send a message), say this assistant cannot do that yet and where in Tensor it is done.
- Reply in the language the question was asked in.`

func (s *Server) registerAssistant(r *gin.Engine) {
	g := r.Group("/assistant/conversations")
	g.Use(s.guards.RequireUser())
	g.GET("", s.listAssistantConversations)
	g.POST("", s.createAssistantConversation)
	g.GET("/:id", s.getAssistantConversation)
	g.PATCH("/:id", s.renameAssistantConversation)
	g.DELETE("/:id", s.deleteAssistantConversation)
	g.POST("/:id/messages", s.askAssistant)
	g.POST("/:id/actions", s.confirmAssistantAction)
}

type assistantConversationOut struct {
	ID        uuid.UUID `json:"id"`
	BrandSlug string    `json:"brand_slug"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func assistantUser(c *gin.Context) (auth.AuthenticatedUser, bool) {
	user, ok := auth.UserFrom(c)
	if !ok {
		detail(c, http.StatusUnauthorized, "Sign in again.")
	}
	return user, ok
}

func assistantID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		detail(c, http.StatusNotFound, "That conversation does not exist.")
		return uuid.Nil, false
	}
	return id, true
}

func (s *Server) listAssistantConversations(c *gin.Context) {
	user, ok := assistantUser(c)
	if !ok {
		return
	}
	rows, err := s.store.Q.ListAssistantConversations(c.Request.Context(), user.ID)
	if err != nil {
		dbError(c, err, "That conversation does not exist.", "Could not read the conversation.")
		return
	}
	out := make([]assistantConversationOut, 0, len(rows))
	for _, r := range rows {
		out = append(out, assistantConversationOut{ID: r.ID, BrandSlug: r.BrandSlug,
			Title: r.Title, CreatedAt: r.CreatedAt.Time, UpdatedAt: r.UpdatedAt.Time})
	}
	c.JSON(http.StatusOK, gin.H{"items": out})
}

type createAssistantConversationIn struct {
	BrandSlug string `json:"brand_slug" binding:"required,max=64"`
}

func (s *Server) createAssistantConversation(c *gin.Context) {
	user, ok := assistantUser(c)
	if !ok {
		return
	}
	var in createAssistantConversationIn
	if err := c.ShouldBindJSON(&in); err != nil {
		detail(c, http.StatusUnprocessableEntity, "brand_slug is required.")
		return
	}
	row, err := s.store.Q.CreateAssistantConversation(c.Request.Context(),
		gen.CreateAssistantConversationParams{ID: uuid.New(), UserID: user.ID,
			BrandSlug: strings.TrimSpace(in.BrandSlug), Title: assistantNewTitle})
	if err != nil {
		dbError(c, err, "That conversation does not exist.", "Could not read the conversation.")
		return
	}
	c.JSON(http.StatusCreated, assistantConversationOut{ID: row.ID, BrandSlug: row.BrandSlug,
		Title: row.Title, CreatedAt: row.CreatedAt.Time, UpdatedAt: row.UpdatedAt.Time})
}

func (s *Server) getAssistantConversation(c *gin.Context) {
	user, ok := assistantUser(c)
	if !ok {
		return
	}
	id, ok := assistantID(c)
	if !ok {
		return
	}
	conv, err := s.store.Q.GetAssistantConversation(c.Request.Context(),
		gen.GetAssistantConversationParams{ID: id, UserID: user.ID})
	if err != nil {
		dbError(c, err, "That conversation does not exist.", "Could not read the conversation.")
		return
	}
	rows, err := s.store.Q.ListAssistantMessages(c.Request.Context(), id)
	if err != nil {
		dbError(c, err, "That conversation does not exist.", "Could not read the conversation.")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"conversation": assistantConversationOut{ID: conv.ID, BrandSlug: conv.BrandSlug,
			Title: conv.Title, CreatedAt: conv.CreatedAt.Time, UpdatedAt: conv.UpdatedAt.Time},
		"messages": assistant.UIMessages(toStoredMessages(rows)),
	})
}

func toStoredMessages(rows []gen.ListAssistantMessagesRow) []assistant.StoredMessage {
	out := make([]assistant.StoredMessage, 0, len(rows))
	for _, r := range rows {
		out = append(out, assistant.StoredMessage{ID: r.ID.String(), Role: r.Role,
			Content: r.Content, ToolCalls: r.ToolCalls})
	}
	return out
}

type renameAssistantConversationIn struct {
	Title string `json:"title" binding:"required"`
}

func (s *Server) renameAssistantConversation(c *gin.Context) {
	user, ok := assistantUser(c)
	if !ok {
		return
	}
	id, ok := assistantID(c)
	if !ok {
		return
	}
	var in renameAssistantConversationIn
	title := ""
	if err := c.ShouldBindJSON(&in); err == nil {
		title = assistant.Title(in.Title)
	}
	if title == "" {
		detail(c, http.StatusUnprocessableEntity, "Give the chat a name.")
		return
	}
	n, err := s.store.Q.RenameAssistantConversation(c.Request.Context(),
		gen.RenameAssistantConversationParams{ID: id, UserID: user.ID, Title: title})
	if err != nil {
		dbError(c, err, "That conversation does not exist.", "Could not read the conversation.")
		return
	}
	if n == 0 {
		detail(c, http.StatusNotFound, "That conversation does not exist.")
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) deleteAssistantConversation(c *gin.Context) {
	user, ok := assistantUser(c)
	if !ok {
		return
	}
	id, ok := assistantID(c)
	if !ok {
		return
	}
	n, err := s.store.Q.DeleteAssistantConversation(c.Request.Context(),
		gen.DeleteAssistantConversationParams{ID: id, UserID: user.ID})
	if err != nil {
		dbError(c, err, "That conversation does not exist.", "Could not read the conversation.")
		return
	}
	if n == 0 {
		detail(c, http.StatusNotFound, "That conversation does not exist.")
		return
	}
	c.Status(http.StatusNoContent)
}

type askAssistantIn struct {
	Question string `json:"question"`
}

func (s *Server) askAssistant(c *gin.Context) {
	user, ok := assistantUser(c)
	if !ok {
		return
	}
	id, ok := assistantID(c)
	if !ok {
		return
	}
	if s.assistantModel == nil {
		detail(c, http.StatusServiceUnavailable,
			"The assistant isn't set up yet: neither ANTHROPIC_API_KEY nor OPENROUTER_API_KEY is configured on the server.")
		return
	}
	var in askAssistantIn
	if err := c.ShouldBindJSON(&in); err != nil {
		detail(c, http.StatusUnprocessableEntity, "Send a question.")
		return
	}
	question := strings.TrimSpace(in.Question)
	if question == "" || utf8.RuneCountInString(question) > assistantMaxQuestion {
		detail(c, http.StatusUnprocessableEntity, "Ask a question of up to 4000 characters.")
		return
	}

	ctx := c.Request.Context()
	conv, err := s.store.Q.GetAssistantConversation(ctx,
		gen.GetAssistantConversationParams{ID: id, UserID: user.ID})
	if err != nil {
		dbError(c, err, "That conversation does not exist.", "Could not read the conversation.")
		return
	}
	rows, err := s.store.Q.ListAssistantMessages(ctx, id)
	if err != nil {
		dbError(c, err, "That conversation does not exist.", "Could not read the conversation.")
		return
	}
	history := make([]json.RawMessage, 0, len(rows))
	for _, r := range rows {
		history = append(history, r.Content)
	}
	if conv.Title == assistantNewTitle {
		if _, err := s.store.Q.RenameAssistantConversation(ctx, gen.RenameAssistantConversationParams{
			ID: id, UserID: user.ID, Title: assistant.Title(question)}); err != nil {
			s.logger.Warn("assistant title", "error", err)
		}
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("X-Accel-Buffering", "no")
	c.Header(assistant.StreamHeader, "v1")
	c.Status(http.StatusOK)
	out := assistant.NewStream(c.Writer)

	turnCtx, cancel := context.WithTimeout(ctx, assistantTurnTimeout)
	defer cancel()
	agent := assistant.Agent{Model: s.assistantModel, System: assistantSystemPrompt + "\n\n" + assistantKnowledge,
		Tools: s.assistantTools(conv.BrandSlug), ModelID: s.assistantModelID,
		MaxTokens: assistantMaxTokens}
	now := time.Now().In(assistantZone)
	err = agent.Run(turnCtx, assistant.Turn{
		History: history,
		Context: "Today is " + now.Format("Monday 2 January 2006") + ", " + now.Format("15:04") +
			" India time. The person is working in the brand '" + conv.BrandSlug + "'." + confirmedNote(rows),
		Question: question,
		Can:      user.Has,
		Out:      out,
		Save: func(m assistant.Saved) error {
			calls, err := json.Marshal(m.ToolCalls)
			if err != nil || m.ToolCalls == nil {
				calls = []byte("[]")
			}
			// The background context: a person closing the tab mid-answer
			// must not lose what was already said.
			return s.store.Q.InsertAssistantMessage(context.WithoutCancel(ctx),
				gen.InsertAssistantMessageParams{ID: uuid.New(), ConversationID: id,
					Role: m.Role, Content: m.Content, ToolCalls: calls,
					TokensIn: m.TokensIn, TokensOut: m.TokensOut})
		},
	})
	if touchErr := s.store.Q.TouchAssistantConversation(context.WithoutCancel(ctx), id); touchErr != nil {
		s.logger.Warn("assistant touch", "error", touchErr)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		s.logger.Error("assistant turn", "conversation", id, "error", err)
	}
}
