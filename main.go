package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gen2brain/go-fitz"
	"github.com/otiai10/gosseract/v2"
	"github.com/pdfcpu/pdfcpu/pkg/api"
)

type config struct {
	pattern    string
	outputDir  string
	debug      bool
	debugDir   string
	cropLeft   float64
	cropTop    float64
	cropRight  float64
	cropBottom float64
	languages  []string
	overwrite  bool
	keepGoing  bool
	dpi        int
}

func main() {
	cfg := parseFlags()
	if err := validateConfig(cfg); err != nil {
		log.Fatal(err)
	}
	configureTessdataPrefix()

	files, err := filepath.Glob(cfg.pattern)
	if err != nil {
		log.Fatalf("invalid input pattern %q: %v", cfg.pattern, err)
	}
	files = filterRegularPDFs(files, cfg.outputDir)
	if len(files) == 0 {
		log.Fatalf("no PDF files found using pattern %q", cfg.pattern)
	}

	if err := os.MkdirAll(cfg.outputDir, 0o755); err != nil {
		log.Fatalf("cannot create output directory: %v", err)
	}
	if cfg.debug {
		if err := os.MkdirAll(cfg.debugDir, 0o755); err != nil {
			log.Fatalf("cannot create debug directory: %v", err)
		}
	}

	fmt.Printf("Found %d PDF file(s).\n", len(files))
	succeeded, failed := 0, 0
	for i, inputFile := range files {
		fmt.Printf("\n[%d/%d] Processing %s\n", i+1, len(files), inputFile)
		outputFile, err := processPDF(inputFile, cfg)
		if err != nil {
			failed++
			log.Printf("FAILED %s: %v", inputFile, err)
			if !cfg.keepGoing {
				os.Exit(1)
			}
			continue
		}
		succeeded++
		fmt.Printf("Created: %s\n", outputFile)
	}

	fmt.Printf("\nFinished. Success: %d, Failed: %d\n", succeeded, failed)
	if failed > 0 {
		os.Exit(1)
	}
}

func parseFlags() config {
	var cfg config
	var languageList string
	flag.StringVar(&cfg.pattern, "pattern", "*.pdf", "PDF glob pattern in the current folder")
	flag.StringVar(&cfg.outputDir, "output", "converted", "directory for converted PDFs")
	flag.BoolVar(&cfg.debug, "debug", false, "save rendered page and cropped OCR images")
	flag.StringVar(&cfg.debugDir, "debug-dir", "debug", "directory for debug images")
	flag.Float64Var(&cfg.cropLeft, "crop-left", 0.00, "crop left edge, from 0.0 to 1.0")
	flag.Float64Var(&cfg.cropTop, "crop-top", 0.00, "crop top edge, from 0.0 to 1.0")
	flag.Float64Var(&cfg.cropRight, "crop-right", 1.00, "crop right edge, from 0.0 to 1.0")
	flag.Float64Var(&cfg.cropBottom, "crop-bottom", 0.15, "crop bottom edge, from 0.0 to 1.0")
	flag.StringVar(&languageList, "lang", "eng", "Tesseract languages separated by commas, e.g. eng,chi_tra")
	flag.BoolVar(&cfg.overwrite, "overwrite", false, "overwrite an existing same-name output PDF")
	flag.BoolVar(&cfg.keepGoing, "keep-going", true, "continue processing after a file fails")
	flag.IntVar(&cfg.dpi, "dpi", 300, "DPI used to render page 1 for OCR")
	flag.Parse()

	for _, language := range strings.Split(languageList, ",") {
		if language = strings.TrimSpace(language); language != "" {
			cfg.languages = append(cfg.languages, language)
		}
	}
	return cfg
}

func validateConfig(cfg config) error {
	values := []struct {
		name  string
		value float64
	}{
		{"crop-left", cfg.cropLeft}, {"crop-top", cfg.cropTop},
		{"crop-right", cfg.cropRight}, {"crop-bottom", cfg.cropBottom},
	}
	for _, item := range values {
		if item.value < 0 || item.value > 1 {
			return fmt.Errorf("-%s must be between 0.0 and 1.0", item.name)
		}
	}
	if cfg.cropLeft >= cfg.cropRight {
		return errors.New("-crop-left must be smaller than -crop-right")
	}
	if cfg.cropTop >= cfg.cropBottom {
		return errors.New("-crop-top must be smaller than -crop-bottom")
	}
	if len(cfg.languages) == 0 {
		return errors.New("at least one Tesseract language is required")
	}
	if cfg.dpi < 72 || cfg.dpi > 1200 {
		return errors.New("-dpi must be between 72 and 1200")
	}
	return nil
}

func filterRegularPDFs(files []string, outputDir string) []string {
	var result []string
	absoluteOutput, _ := filepath.Abs(outputDir)
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || !strings.EqualFold(filepath.Ext(path), ".pdf") {
			continue
		}
		absolutePath, _ := filepath.Abs(path)
		if isInsideDirectory(absolutePath, absoluteOutput) {
			continue
		}
		result = append(result, path)
	}
	sort.Strings(result)
	return result
}

func isInsideDirectory(path, dir string) bool {
	relative, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator))
}

func processPDF(inputFile string, cfg config) (string, error) {
	tempDir, err := os.MkdirTemp("", "pdf-title-ocr-*")
	if err != nil {
		return "", fmt.Errorf("create temporary directory: %w", err)
	}
	defer os.RemoveAll(tempDir)

	rotatedFile := filepath.Join(tempDir, "rotated.pdf")

	// nil page selection means rotate every page 90 degrees counter-clockwise.
	if err := api.RotateFile(inputFile, rotatedFile, 270, nil, nil); err != nil {
		return "", fmt.Errorf("rotate all PDF pages: %w", err)
	}

	// Render the already-rotated PDF page in memory using go-fitz.
	renderedImage, err := renderFirstPageImage(rotatedFile, cfg.dpi)
	if err != nil {
		return "", fmt.Errorf("decode rendered first page: %w", err)
	}

	cropRect := percentageRect(renderedImage.Bounds(), cfg)
	croppedImage, err := cropImage(renderedImage, cropRect)
	if err != nil {
		return "", err
	}
	fmt.Printf("Rendered bounds: %v; crop: %v\n", renderedImage.Bounds(), cropRect)

	if cfg.debug {
		debugBase := safeDebugBase(inputFile)
		pagePath := filepath.Join(cfg.debugDir, debugBase+"_rendered_page1.png")
		cropPath := filepath.Join(cfg.debugDir, debugBase+"_crop.png")

		if err := savePNG(pagePath, renderedImage); err != nil {
			return "", fmt.Errorf("save rendered-page debug image: %w", err)
		}
		if err := savePNG(cropPath, croppedImage); err != nil {
			return "", fmt.Errorf("save crop debug image: %w", err)
		}
		fmt.Printf("Debug rendered page: %s\n", pagePath)
		fmt.Printf("Debug crop: %s\n", cropPath)
	}

	text, err := ocrImage(croppedImage, cfg.languages)
	if err != nil {
		return "", fmt.Errorf("OCR title area: %w", err)
	}
	fmt.Printf("OCR text: %q\n", text)

	baseName := cleanFilename(text)
	if baseName == "" {
		return "", errors.New("OCR produced no usable filename; rerun with -debug and inspect the crop")
	}

	outputFile := filepath.Join(cfg.outputDir, baseName+".pdf")
	if cfg.overwrite {
		if err := os.Remove(outputFile); err != nil && !os.IsNotExist(err) {
			return "", fmt.Errorf("remove existing output: %w", err)
		}
	} else {
		outputFile = uniqueFilename(outputFile)
	}
	if err := api.OptimizeFile(rotatedFile, outputFile, nil); err != nil {
		return "", fmt.Errorf("write final PDF: %w", err)
	}
	return outputFile, nil
}

func renderFirstPageImage(pdfPath string, dpi int) (image.Image, error) {
	doc, err := fitz.New(pdfPath)
	if err != nil {
		return nil, fmt.Errorf("open PDF with go-fitz: %w", err)
	}
	defer doc.Close()

	// go-fitz uses 0-based indexing for pages
	img, err := doc.ImageDPI(0, float64(dpi))
	if err != nil {
		return nil, fmt.Errorf("render page 1: %w", err)
	}
	return img, nil
}

func percentageRect(bounds image.Rectangle, cfg config) image.Rectangle {
	width, height := bounds.Dx(), bounds.Dy()
	return image.Rect(
		bounds.Min.X+int(float64(width)*cfg.cropLeft),
		bounds.Min.Y+int(float64(height)*cfg.cropTop),
		bounds.Min.X+int(float64(width)*cfg.cropRight),
		bounds.Min.Y+int(float64(height)*cfg.cropBottom),
	)
}

func cropImage(src image.Image, rect image.Rectangle) (image.Image, error) {
	rect = rect.Intersect(src.Bounds())
	if rect.Empty() {
		return nil, fmt.Errorf("crop rectangle is outside image bounds: %v", src.Bounds())
	}
	subImager, ok := src.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if !ok {
		return nil, errors.New("image type does not support cropping")
	}
	return subImager.SubImage(rect), nil
}

func savePNG(path string, img image.Image) error {
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return png.Encode(file, img)
}

func ocrImage(img image.Image, languages []string) (string, error) {
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		return "", err
	}
	client := gosseract.NewClient()
	defer client.Close()
	if err := client.SetLanguage(languages...); err != nil {
		return "", err
	}
	_ = client.SetVariable("user_defined_dpi", "300")
	_ = client.SetVariable("preserve_interword_spaces", "1")

	modes := []gosseract.PageSegMode{
		gosseract.PSM_SINGLE_LINE,
		gosseract.PSM_SINGLE_BLOCK,
		gosseract.PSM_SPARSE_TEXT,
		gosseract.PSM_AUTO,
	}
	bestText := ""
	for _, mode := range modes {
		client.SetPageSegMode(mode)
		if err := client.SetImageFromBytes(buffer.Bytes()); err != nil {
			return "", err
		}
		text, err := client.Text()
		if err == nil {
			text = strings.TrimSpace(text)
			if scoreOCRText(text) > scoreOCRText(bestText) {
				bestText = text
			}
		}
	}
	return bestText, nil
}

func scoreOCRText(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	score := 0
	for _, r := range text {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r > 127:
			score += 2
		case r == ' ', r == '-', r == '_', r == '.', r == '/':
			score++
		}
	}
	if utf8.RuneCountInString(text) > 160 {
		score -= 50
	}
	return score
}

func cleanFilename(input string) string {
	spaceRE := regexp.MustCompile(`\s+`)
	invalidRE := regexp.MustCompile(`[\/\\:*?"<>|\r\n\t]+`)
	underscoresRE := regexp.MustCompile(`_+`)
	for _, line := range strings.Split(strings.TrimSpace(input), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		line = spaceRE.ReplaceAllString(line, "_")
		line = invalidRE.ReplaceAllString(line, "")
		line = underscoresRE.ReplaceAllString(line, "_")
		line = strings.Trim(line, "._- ")
		return truncateUTF8(line, 120)
	}
	return ""
}

func truncateUTF8(value string, maxRunes int) string {
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	return string(runes[:maxRunes])
}

func uniqueFilename(filename string) string {
	if _, err := os.Stat(filename); os.IsNotExist(err) {
		return filename
	}
	extension := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, extension)
	for i := 1; i <= 9999; i++ {
		candidate := fmt.Sprintf("%s_%d%s", base, i, extension)
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
	return fmt.Sprintf("%s_%d%s", base, os.Getpid(), extension)
}

func safeDebugBase(inputFile string) string {
	base := strings.TrimSuffix(filepath.Base(inputFile), filepath.Ext(inputFile))
	base = regexp.MustCompile(`[^A-Za-z0-9._-]+`).ReplaceAllString(base, "_")
	base = strings.Trim(base, "._-")
	if base == "" {
		return "document"
	}
	return base
}

func configureTessdataPrefix() {
	if os.Getenv("TESSDATA_PREFIX") != "" {
		return
	}
	executablePath, err := os.Executable()
	if err != nil {
		return
	}
	executableDir := filepath.Dir(executablePath)
	for _, candidate := range []string{
		filepath.Join(executableDir, "tessdata"),
		filepath.Join(executableDir, "share", "tessdata"),
	} {
		info, statErr := os.Stat(candidate)
		if statErr == nil && info.IsDir() {
			_ = os.Setenv("TESSDATA_PREFIX", candidate)
			return
		}
	}
}
