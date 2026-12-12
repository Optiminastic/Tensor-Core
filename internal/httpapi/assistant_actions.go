package httpapi

// Confirmed actions. The model never starts anything: prepare_model_file only
// proposes a build, and the person's click on Generate 3MF lands here. The
// proposal is read back from the person's own conversation, its order and
// product are worked out afresh, and the build is queued through the same
// path Product Creation uses - so the same permission, the same reuse of a
// finished build, the same worker.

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

// storedProposal is one proposed action found in a conversation.
type storedProposal struct {
	messageID uuid.UUID
	calls     []assistant.ToolCall
	index     int
	proposal  modelFileProposal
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
	build, brand, ok := s.startProposedBuild(c, found.proposal, user.ID)
	if !ok {
		return
	}
	s.recordConfirmed(ctx, found, build, user.ID)
	c.JSON(http.StatusOK, confirmActionOut{Brand: brand, Build: buildDTO(build)})
}

// findProposal finds the prepare_model_file step with that id that said the
// order can be built.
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
			if call.ID != callID || call.Name != buildModelFileTool {
				continue
			}
			var out struct {
				modelFileProposal
				CanBuild bool `json:"can_build"`
			}
			raw, _ := json.Marshal(call.Output)
			if json.Unmarshal(raw, &out) != nil || !out.CanBuild || out.OrderNumber == "" {
				detail(c, http.StatusUnprocessableEntity, "That step has nothing to build.")
				return storedProposal{}, false
			}
			return storedProposal{messageID: r.ID, calls: calls, index: i, proposal: out.modelFileProposal}, true
		}
	}
	detail(c, http.StatusNotFound, "That step is not in this conversation.")
	return storedProposal{}, false
}

// startProposedBuild re-reads the order and queues its build.
func (s *Server) startProposedBuild(c *gin.Context, p modelFileProposal, userID string) (gen.ProductCreationBuild, string, bool) {
	ctx := c.Request.Context()
	brand := p.Brand
	order, err := s.store.Q.FindOrderByNumberForBrand(ctx, gen.FindOrderByNumberForBrandParams{
		BrandSlug: &brand, Number: p.OrderNumber,
	})
	if err != nil {
		dbError(c, err, "That order no longer exists.", "Could not read the order.")
		return gen.ProductCreationBuild{}, "", false
	}
	product := registryProduct
	if p.ProductCode != "" {
		if len(p.ProductCode) > maxRegistryCodeLen {
			detail(c, http.StatusUnprocessableEntity, "That registry product code is too long.")
			return gen.ProductCreationBuild{}, "", false
		}
		product = registryCodePrefix + p.ProductCode
	}
	parts, problem := s.registryParts(ctx, order, p.ProductCode)
	if problem != "" {
		detail(c, http.StatusUnprocessableEntity, problem)
		return gen.ProductCreationBuild{}, "", false
	}
	build, status, problem := s.queueProductBuild(ctx, productBuildRequest{
		order: order, product: product, variant: registryVariant(parts), requestedBy: userID,
	})
	if problem != "" {
		detail(c, status, problem)
		return gen.ProductCreationBuild{}, "", false
	}
	return build, brand, true
}

// recordConfirmed marks the step as confirmed, so the reopened chat shows the
// build instead of the button and the next question knows it happened.
func (s *Server) recordConfirmed(ctx context.Context, found storedProposal, build gen.ProductCreationBuild, userID string) {
	call := &found.calls[found.index]
	out := map[string]any{}
	raw, _ := json.Marshal(call.Output)
	_ = json.Unmarshal(raw, &out)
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
			if !ok || call.Name != buildModelFileTool || out["build_id"] == nil {
				continue
			}
			done = append(done, "the 3MF for order "+str(out["order_number"])+
				" (build "+str(out["build_id"])+", confirmed "+str(out["confirmed_at"])+")")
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
