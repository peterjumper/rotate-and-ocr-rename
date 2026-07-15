# rotate-and-ocr-rename

Rotate PDF pages, OCR the first-page title area, and rename output PDFs automatically.

## Windows amd64 build (includes Tesseract runtime)

This repository includes a GitHub Actions workflow:

- `.github/workflows/build-windows-amd64.yml`

On every push to `main` (and manual trigger), it builds:

- `dist/windows-amd64/ocr-rename.exe`
- `dist/windows-amd64/*.dll` (Tesseract/Leptonica runtime and dependencies)
- `dist/windows-amd64/tessdata/eng.traineddata`
- `dist/ocr-rename-windows-amd64.zip`

Download the artifact from the workflow run, then keep these together when distributing:

1. `ocr-rename.exe`
2. all bundled `.dll` files
3. `tessdata` folder

The app auto-detects `./tessdata` next to the executable if `TESSDATA_PREFIX` is not set.
