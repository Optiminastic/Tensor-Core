package httpapi

// Confirmed actions. The model never starts anything: prepare_model_file and
// prepare_custom_model_file only propose a build, and the person's click on
// Generate 3MF lands here. The proposal is read back from the person's own
// conversation, its order, product and values are worked out afresh, and the
// build is queued through the same path Product Creation uses - so the same
// permission, the same reuse of a finished build, the same worker.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/assistant"
	"github.com/Optiminastic/tensor-core/internal/auth"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
)

type confirmActionIn struct {
	ToolCallID string `json:"tool_call_id"`
}

type confirmActionOut struct {
	Brand string               `json:"brand"`
	Build productBuildResponse `json:"build"`
}

// storedProposal is one proposed action found in a conversation, with its
// output as stored. Only the fields each kind needs are read from it, and
// every one is checked again before anything is queued.
type storedProposal struct {
	messageID uuid.UUID
	calls     []assistant.ToolCall
	index     int
	name      string
	output    json.RawMessage
}

// customStart is a queued custom build and the brand it is under.
type customStart struct {
	build gen.ProductCreationBuild
	brand string
}

func (s *Server) confirmAssistantAction(c *gin.Context) {
	user, ok := assistantUser(c)
	if !ok {
		return
	}
	id, ok := assistantID(c)
	if !ok {
		return
	}
	var in confirmActionIn
	if err := c.ShouldBindJSON(&in); err != nil || strings.TrimSpace(in.ToolCallID) == "" {
		detail(c, http.StatusUnprocessableEntity, "Say which step to confirm.")
		return
	}
	if !user.Has(auth.ProductionRead.Key()) {
		detail(c, http.StatusForbidden, "Your role does not allow building print files.")
		return
	}
	ctx := c.Request.Context()
	if _, err := s.store.Q.GetAssistantConversation(ctx,
		gen.GetAssistantConversationParams{ID: id, UserID: user.ID}); err != nil {
		dbError(c, err, "That conversation does not exist.", "Could not read the conversation.")
		return
	}
	found, ok := s.findProposal(c, id, in.ToolCallID)
	if !ok {
		return
	}
	started, status, problem := s.startProposal(ctx, found, user.ID)
	if problem != "" {
		detail(c, status, problem)
		return
	}
	s.recordConfirmed(ctx, found, started.build, user.ID)
	c.JSON(http.StatusOK, confirmActionOut{Brand: started.brand, Build: buildDTO(started.build)})
}

// startProposal queues the build a proposal describes.
func (s *Server) startProposal(ctx context.Context, found storedProposal, userID string) (customStart, int, string) {
	if found.name == customModelFileTool {
		var p struct {
			OrderNumber string            `json:"order_number"`
			Brand       string            `json:"brand"`
			SKU         string            `json:"sku"`
			Item        int               `json:"item"`
			Values      map[string]string `json:"values"`
		}
		if json.Unmarshal(found.output, &p) != nil || p.SKU == "" {
			return customStart{}, http.StatusUnprocessableEntity, "That step has nothing to build."
		}
		in := customModelRequest{SKU: p.SKU, Item: p.Item, Values: p.Values, Brand: p.Brand}
		if p.OrderNumber != manualOrderNumber {
			in.Order = p.OrderNumber
		}
		return s.startCustomBuild(ctx, in, userID)
	}
	var p modelFileProposal
	if json.Unmarshal(found.output, &p) != nil || p.OrderNumber == "" {
		return customStart{}, http.StatusUnprocessableEntity, "That step has nothing to build."
	}
	return s.startProposedBuild(ctx, p, userID)
}

// findProposal finds the proposing step with that id that said it can build.
func (s *Server) findProposal(c *gin.Context, conversation uuid.UUID, callID string) (storedProposal, bool) {
	rows, err := s.store.Q.ListAssistantMessages(c.Request.Context(), conversation)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not read the conversation.")
		return storedProposal{}, false
	}
	for _, r := range rows {
		var calls []assistant.ToolCall
		if json.Unmarshal(r.ToolCalls, &calls) != nil {
			continue
		}
		for i, call := range calls {
			if call.ID != callID || (call.Name != buildModelFileTool && call.Name != customModelFileTool) {
				continue
			}
			raw, _ := json.Marshal(call.Output)
			var out struct {
				CanBuild bool `json:"can_build"`
			}
			if json.Unmarshal(raw, &out) != nil || !out.CanBuild {
				detail(c, http.StatusUnprocessableEntity, "That step has nothing to build.")
				return storedProposal{}, false
			}
			return storedProposal{messageID: r.ID, calls: calls, index: i, name: call.Name, output: raw}, true
		}
	}
	detail(c, http.StatusNotFound, "That step is not in this conversation.")
	return storedProposal{}, false
}

// startProposedBuild re-reads the order and queues its registry build.
func (s *Server) startProposedBuild(ctx context.Context, p modelFileProposal, userID string) (customStart, int, string) {
	brand := p.Brand
	order, err := s.store.Q.FindOrderByNumberForBrand(ctx, gen.FindOrderByNumberForBrandParams{
		BrandSlug: &brand, Number: p.OrderNumber,
	})
	if isNoRows(err) {
		return customStart{}, http.StatusNotFound, "That order no longer exists."
	}
	if err != nil {
		return customStart{}, http.StatusInternalServerError, "Could not read the order."
	}
	product := registryProduct
	if p.ProductCode != "" {
		if len(p.ProductCode) > maxRegistryCodeLen {
			return customStart{}, http.StatusUnprocessableEntity, "That registry product code is too long."
		}
		product = registryCodePrefix + p.ProductCode
	}
	parts, problem := s.registryParts(ctx, order, p.ProductCode)
	if problem != "" {
		return customStart{}, http.StatusUnprocessableEntity, problem
	}
	build, status, problem := s.queueProductBuild(ctx, productBuildRequest{
		order: order, product: product, variant: registryVariant(parts), requestedBy: userID,
	})
	return customStart{build: build, brand: brand}, status, problem
}

// recordConfirmed marks the step as confirmed, so the reopened chat shows the
// build instead of the button and the next question knows it happened.
func (s *Server) recordConfirmed(ctx context.Context, found storedProposal, build gen.ProductCreationBuild, userID string) {
	call := &found.calls[found.index]
	out := map[string]any{}
	_ = json.Unmarshal(found.output, &out)
	out["needs_confirmation"] = false
	out["confirmed_at"] = time.Now().In(assistantZone).Format("2006-01-02 15:04")
	out["build_id"] = build.ID.String()
	call.Output = out
	calls, err := json.Marshal(found.calls)
	if err != nil {
		return
	}
	if _, err := s.store.Q.SetAssistantMessageToolCalls(context.WithoutCancel(ctx), gen.SetAssistantMessageToolCallsParams{
		ToolCalls: calls, ID: found.messageID, UserID: userID,
	}); err != nil {
		s.logger.Warn("assistant confirm record", "error", err)
	}
}

// confirmedNote lists the builds confirmed earlier in a conversation, for the
// context note: the model's own history still shows them as proposals.
func confirmedNote(rows []gen.ListAssistantMessagesRow) string {
	var done []string
	for _, r := range rows {
		var calls []assistant.ToolCall
		if json.Unmarshal(r.ToolCalls, &calls) != nil {
			continue
		}
		for _, call := range calls {
			out, ok := call.Output.(map[string]any)
			if !ok || (call.Name != buildModelFileTool && call.Name != customModelFileTool) || out["build_id"] == nil {
				continue
			}
			what := "the 3MF for order " + str(out["order_number"])
			if call.Name == customModelFileTool {
				what = "a custom 3MF (" + str(out["sku"]) + ", " + str(out["order_number"]) + ")"
			}
			done = append(done, what+" (build "+str(out["build_id"])+", confirmed "+str(out["confirmed_at"])+")")
		}
	}
	if len(done) == 0 {
		return ""
	}
	return " Confirmed in this chat already: " + strings.Join(done, "; ") + "."
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
