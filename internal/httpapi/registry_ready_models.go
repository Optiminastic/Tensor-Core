package httpapi

// Registry design files that are READY MODELS: a .3mf printed as it is.
//
// A registry design file used to mean a .scad template, rendered for every
// order from what the customer typed. A product nobody personalises - a plain
// cake topper - already has its print: the designer's .3mf. It lives in the
// registry beside the templates, is linked to a SKU the same way, and is sent
// to the printer untouched: no render, no field mapping, no colour scheme. Its
// colours are the ones written in the file (see meshio's Bambu reader).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/meshio"
	"github.com/Optiminastic/tensor-core/internal/obs"
	"github.com/Optiminastic/tensor-core/internal/production"
)

// readyModelExt is the one ready-model format: a Bambu Studio / 3MF project.
const readyModelExt = ".3mf"

// templateKind is what a registry design file is, from its file name: "3mf"
// for a ready model printed as it is, "scad" for a template built per order.
func templateKind(filename string) string {
	if isReadyModelFile(filename) {
		return "3mf"
	}
	return "scad"
}

func isReadyModelFile(name string) bool {
	return strings.EqualFold(filepath.Ext(strings.TrimSpace(name)), readyModelExt)
}

// isReadyModelTemplate reports whether a registry design file key is a ready
// model (.3mf) rather than a template.
func (s *Server) isReadyModelTemplate(ctx context.Context, key string) bool {
	tmpl, err := s.store.Q.GetActiveTemplate(ctx, key)
	return err == nil && isReadyModelFile(tmpl.StorageKey)
}

// readyModelForSKU is the print for a SKU whose registry design file is a
// ready model, or ok=false when the SKU prints from a template or from nothing.
//
// The file goes to the job exactly as uploaded. Material is left empty, as it
// is for every job Tensor renders, so a pack's plain and personalised toppers
// group onto the same beds.
func (s *Server) readyModelForSKU(ctx context.Context, sku string) (*production.DesignFacts, bool) {
	variant, err := s.store.Q.FindVariantBySKU(ctx, strings.TrimSpace(sku))
	if err != nil {
		return nil, false
	}
	rows, err := s.store.Q.ListVariantDesigns(ctx, variant.ID)
	if err != nil {
		return nil, false
	}
	for _, r := range rows {
		if r.TemplateKey == nil || strings.EqualFold(r.Role, designRolePreview) {
			continue
		}
		tmpl, err := s.store.Q.GetActiveTemplate(ctx, *r.TemplateKey)
		if err != nil || !isReadyModelFile(tmpl.StorageKey) {
			continue
		}
		asset, err := s.store.Q.GetFileAsset(ctx, tmpl.FileID)
		if err != nil {
			continue
		}
		fileID := asset.ID
		return &production.DesignFacts{
			Colours:     s.designFileColours(ctx, asset.StorageKey),
			PrintFileID: &fileID,
			BboxXMM:     db.NumFloatPtr(asset.BboxXMm),
			BboxYMM:     db.NumFloatPtr(asset.BboxYMm),
			BboxZMM:     db.NumFloatPtr(asset.BboxZMm),
		}, true
	}
	return nil, false
}

// readyModelRefusal is why bytes uploaded as a ready model cannot be one, or
// "" when they can: a model Tensor can read, and a model rather than a sliced
// plate (a .gcode.3mf is somebody else's finished bed, not a product).
func readyModelRefusal(data []byte) string {
	if meshio.IsSlicedPlate(data) {
		return "That is a sliced plate (.gcode.3mf). Upload the project .3mf, the model before slicing."
	}
	if _, err := meshio.Read3MF(data); err != nil {
		return "That .3mf has no model Tensor can read: " + err.Error()
	}
	return ""
}

// readyModelBBox measures an uploaded ready model, for the bed packer.
func readyModelBBox(data []byte) (x, y, z *float64) {
	tmp, err := os.CreateTemp("", "tensor-ready-model-*"+readyModelExt)
	if err != nil {
		return nil, nil, nil
	}
	path := tmp.Name()
	defer func() { _ = os.Remove(path) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return nil, nil, nil
	}
	_ = tmp.Close()
	return modelBBox(path, readyModelExt)
}

// designFileColoursCache holds the colours read from each model file, by
// storage key. A key names one uploaded file and is never overwritten (a new
// upload is a new key), so an answer never goes stale; caching it saves a
// download per job for a pack that makes ten of them at once.
var designFileColoursCache sync.Map

// storeReadyModel stores an uploaded .3mf as the next version of a registry
// design file, the way uploadDesignTemplate stores a .scad: the previous
// version retired, not deleted, in the same transaction.
//
// None of the .scad checks apply - there are no variables to declare and no
// fonts to load, because nothing renders it. What is checked is that it is a
// model at all, and it is measured once here so every job printing it carries
// its size for the bed packer.
func (s *Server) storeReadyModel(c *gin.Context, key, filename string, data []byte) {
	ctx := c.Request.Context()
	if refusal := readyModelRefusal(data); refusal != "" {
		detail(c, http.StatusUnprocessableEntity, refusal)
		return
	}
	bx, by, bz := readyModelBBox(data)

	fileID := uuid.New()
	storageKey := fmt.Sprintf("templates/%s/%s%s", key, fileID, readyModelExt)
	if err := s.storage.Put(ctx, storageKey, bytes.NewReader(data), int64(len(data)), "model/3mf"); err != nil {
		obs.FromContext(ctx).Error("could not store a ready model", "key", key, "error", err)
		detail(c, http.StatusBadGateway, "Could not store the .3mf file.")
		return
	}
	actor := currentUserID(c)
	var notes *string
	if n := strings.TrimSpace(c.PostForm("notes")); n != "" {
		notes = &n
	}

	var created gen.DesignTemplate
	err := s.store.InTx(ctx, func(q *gen.Queries) error {
		asset, err := q.InsertFileAsset(ctx, gen.InsertFileAssetParams{
			ID: fileID, Filename: filename, ContentType: "model/3mf",
			SizeBytes: int64(len(data)), StorageKey: storageKey, UploadedBy: actor,
			BboxXMm: bx, BboxYMm: by, BboxZMm: bz,
		})
		if err != nil {
			return err
		}
		next, err := q.NextTemplateVersion(ctx, key)
		if err != nil {
			return err
		}
		if err := q.SupersedeTemplate(ctx, key); err != nil {
			return err
		}
		created, err = q.InsertTemplate(ctx, gen.InsertTemplateParams{
			ID: uuid.New(), TemplateKey: key, FileID: asset.ID,
			Version: next, UploadedBy: actor, Notes: notes,
		})
		return err
	})
	if err != nil {
		obs.FromContext(ctx).Error("could not record a ready model", "key", key, "error", err)
		detail(c, http.StatusInternalServerError, "Could not record the .3mf file.")
		return
	}
	obs.FromContext(ctx).Info("ready model uploaded", "key", key, "version", created.Version, "by", actor)
	c.JSON(http.StatusCreated, templateResponse{
		Key: key, Version: created.Version, Filename: filename,
		SizeBytes: int64(len(data)), UploadedBy: actor, Notes: notes,
		CreatedAt: db.Time(created.CreatedAt), Source: "uploaded", Kind: "3mf",
	})
}

// attachReadyModel gives an existing job its SKU's registry ready model, for
// Rebuild model on a product that prints a .3mf.
//
// A ready model is attached when a job is CREATED. A job created before its
// product was set up - an order that arrived first - never got one, and Rebuild
// refused it ("uploaded rather than rendered"). It now does what an operator's
// Upload model would: attach the file, record its colours, clear the
// no-model issue, and re-plate an open bed that already holds the job.
func (s *Server) attachReadyModel(c *gin.Context, job gen.ProductionJob, facts *production.DesignFacts) {
	ctx := c.Request.Context()
	params := gen.SetProductionJobPrintFileParams{PrintFileID: facts.PrintFileID, ID: job.ID}
	if len(facts.Colours) > 0 {
		encoded, err := json.Marshal(facts.Colours)
		if err != nil {
			detail(c, http.StatusInternalServerError, "Could not record the file's colours.")
			return
		}
		count := int32(len(facts.Colours))
		params.SetColours, params.Colours, params.ColourCount = true, encoded, &count
	}
	updated, err := s.store.Q.SetProductionJobPrintFile(ctx, params)
	if err != nil {
		detail(c, http.StatusInternalServerError, "Could not attach the .3mf to the job.")
		return
	}
	if err := s.store.Q.ClearJobModelError(ctx, job.ID); err != nil {
		obs.FromContext(ctx).Warn("could not clear the model error", "job", job.JobNumber, "error", err)
	}
	if err := recordJobEvent(ctx, s.store.Q, jobEvent{
		JobID: job.ID, EventType: production.EventModelUploaded, ActorID: currentUserID(c),
		Comment: strPtr("registry ready model (.3mf)"),
	}); err != nil {
		obs.FromContext(ctx).Warn("could not record the ready model", "job", job.JobNumber, "error", err)
	}
	if updated.BatchID != nil {
		if batch, err := s.store.Q.GetBatchByID(ctx, *updated.BatchID); err == nil &&
			(batch.Status == production.BatchPendingApproval || batch.Status == production.BatchOpen) {
			s.replateWhenRendersSettle(ctx, updated)
		}
	}
	obs.FromContext(ctx).Info("ready model attached to job", "job", job.JobNumber)
	c.JSON(http.StatusAccepted, s.singleJobDTO(ctx, updated))
}
