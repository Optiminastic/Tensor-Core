// Command loadfonts registers .ttf / .otf files from a directory as design
// fonts, the same way an upload through the Registry page would
// (design_fonts.go uploadDesignFont).
//
// It exists for the same reason as cmd/loadtemplates beside it: a product's
// files arrive as a folder from the designer - the Christmas Cake Toppers'
// "Open SCAD/fonts" holds the two script faces its text toppers are written
// in - and a template naming a family Tensor does not have is refused on
// upload, so the fonts must be in before the templates.
//
// Same rules as the upload: a built-in family is refused (it would change how
// existing designs render), and a file already stored (same SHA-256) is left
// as it is, so re-running is harmless.
//
//	go run ./cmd/loadfonts "C:/path/to/fonts"
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/joho/godotenv"

	"github.com/Optiminastic/tensor-core/internal/config"
	"github.com/Optiminastic/tensor-core/internal/db"
	"github.com/Optiminastic/tensor-core/internal/db/gen"
	"github.com/Optiminastic/tensor-core/internal/personalise"
	"github.com/Optiminastic/tensor-core/internal/storage"
)

const uploadedBy = "loadfonts"

func main() {
	_ = godotenv.Load("env/local.env")
	if len(os.Args) < 2 {
		log.Fatal("usage: loadfonts <directory of .ttf / .otf files>")
	}
	dir := os.Args[1]

	cfg := config.Load()
	if cfg.DatabaseURL == "" {
		log.Fatal("DATABASE_URL is not set")
	}
	ctx := context.Background()

	store, err := db.Open(ctx, cfg.DatabaseURL, db.Options{})
	if err != nil {
		log.Fatalf("connect to database: %v", err)
	}
	defer store.Close()

	objects, err := storage.New(ctx, storage.Options{
		Endpoint:           cfg.S3Endpoint,
		AccessKey:          cfg.S3AccessKey,
		SecretKey:          cfg.S3SecretKey,
		Bucket:             cfg.S3Bucket,
		KeyPrefix:          cfg.S3KeyPrefix,
		Secure:             cfg.S3Secure,
		AssumeBucketExists: cfg.S3AssumeBucketExists,
	})
	if err != nil {
		log.Fatalf("object storage unavailable: %v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		log.Fatalf("read %s: %v", dir, err)
	}
	loaded := 0
	for _, entry := range entries {
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if entry.IsDir() || (ext != ".ttf" && ext != ".otf") {
			continue
		}
		if err := loadOne(ctx, store, objects, filepath.Join(dir, entry.Name())); err != nil {
			log.Fatalf("%s: %v", entry.Name(), err)
		}
		loaded++
	}
	fmt.Printf("loaded %d font(s) from %s\n", loaded, dir)
}

func loadOne(ctx context.Context, store *db.Store, objects *storage.Client, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	face, err := personalise.ReadFontFace(data)
	if err != nil {
		return fmt.Errorf("not a font Tensor can use: %w", err)
	}
	for _, fam := range face.Families {
		if personalise.BuiltinFontFamily(fam) {
			return fmt.Errorf("Tensor already has the %q family built in", fam)
		}
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	if existing, err := store.Q.GetDesignFontBySHA(ctx, hash); err == nil {
		fmt.Printf("  %s already stored as %v\n", filepath.Base(path), existing.Families)
		return nil
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("check the font: %w", err)
	}

	filename := filepath.Base(path)
	ext := strings.ToLower(filepath.Ext(filename))
	key := fmt.Sprintf("fonts/%s%s", hash, ext)
	contentType := "font/ttf"
	if ext == ".otf" {
		contentType = "font/otf"
	}
	if err := objects.Put(ctx, key, bytes.NewReader(data), int64(len(data)), contentType); err != nil {
		return fmt.Errorf("store the font: %w", err)
	}
	families := make([]string, len(face.Families))
	for i, f := range face.Families {
		families[i] = strings.ToLower(strings.Join(strings.Fields(f), " "))
	}
	if _, err := store.Q.InsertDesignFont(ctx, gen.InsertDesignFontParams{
		ID: uuid.New(), Families: families, Style: face.Style, Filename: filename,
		StorageKey: key, Sha256: hash, SizeBytes: int64(len(data)), UploadedBy: uploadedBy,
	}); err != nil {
		return fmt.Errorf("record the font: %w", err)
	}
	fmt.Printf("  %s -> %v (%s)\n", filename, face.Families, face.Style)
	return nil
}
