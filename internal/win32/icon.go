package win32

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	shgfiIcon              = 0x000000100
	shgfiLargeIcon         = 0x000000000
	shgfiUseFileAttributes = 0x000000010

	fileAttrNormal    = 0x00000080
	fileAttrDirectory = 0x00000010

	diNormal = 0x0003
	biRGB    = 0
)

type shFileInfoW struct {
	HIcon         windows.Handle
	IIcon         int32
	DwAttributes  uint32
	SzDisplayName [260]uint16
	SzTypeName    [80]uint16
}

type iconInfo struct {
	FIcon    uint32
	XHotspot uint32
	YHotspot uint32
	HbmMask  windows.Handle
	HbmColor windows.Handle
}

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type bitmapInfo struct {
	BmiHeader bitmapInfoHeader
	BmiColors [1]uint32
}

var (
	modGdi32 = windows.NewLazySystemDLL("gdi32.dll")

	procSHGetFileInfoW        = modShell32.NewProc("SHGetFileInfoW")
	procDestroyIcon           = modUser32.NewProc("DestroyIcon")
	procGetIconInfo           = modUser32.NewProc("GetIconInfo")
	procCreateIconIndirect    = modUser32.NewProc("CreateIconIndirect")
	procGetDC                 = modUser32.NewProc("GetDC")
	procReleaseDC             = modUser32.NewProc("ReleaseDC")
	procCreateCompatibleDC    = modGdi32.NewProc("CreateCompatibleDC")
	procDeleteDC              = modGdi32.NewProc("DeleteDC")
	procCreateDIBSection      = modGdi32.NewProc("CreateDIBSection")
	procSelectObject          = modGdi32.NewProc("SelectObject")
	procDeleteObject          = modGdi32.NewProc("DeleteObject")
	procGetDIBits             = modGdi32.NewProc("GetDIBits")
	procDrawIconEx            = modUser32.NewProc("DrawIconEx")
)

var (
	iconCacheMu sync.RWMutex
	iconCache   = make(map[string][]byte)
	iconOrder   []string
	maxIconCache = 512
)

// GetIconPNG returns a cached 32x32 PNG of the Windows Shell icon for the given path/ext/isDir.
func GetIconPNG(path, ext string, isDir bool) ([]byte, error) {
	lowerExt := strings.ToLower(strings.TrimSpace(ext))
	if lowerExt == "" && path != "" && !isDir {
		lowerExt = strings.ToLower(filepath.Ext(path))
	}

	// Cache per-file for executables/shortcuts/icons/folders with custom icons, and by extension for ordinary files.
	cacheKey := "ext:" + lowerExt
	useActualPath := false
	if isDir {
		cacheKey = "dir:"
		// Standard folder icon can be shared cleanly.
	} else if lowerExt == ".exe" || lowerExt == ".lnk" || lowerExt == ".ico" {
		if path != "" {
			cacheKey = "path:" + strings.ToLower(path)
			useActualPath = true
		}
	}

	iconCacheMu.RLock()
	if cached, ok := iconCache[cacheKey]; ok {
		iconCacheMu.RUnlock()
		return cached, nil
	}
	iconCacheMu.RUnlock()

	pngBytes, err := extractShellIconPNG(path, lowerExt, isDir, useActualPath)
	if err != nil || len(pngBytes) == 0 {
		return renderFallbackIconPNG(isDir), nil
	}

	iconCacheMu.Lock()
	if _, exists := iconCache[cacheKey]; !exists {
		if len(iconOrder) >= maxIconCache {
			evict := iconOrder[0]
			iconOrder = iconOrder[1:]
			delete(iconCache, evict)
		}
		iconCache[cacheKey] = pngBytes
		iconOrder = append(iconOrder, cacheKey)
	}
	iconCacheMu.Unlock()

	return pngBytes, nil
}

func extractShellIconPNG(path, ext string, isDir, useActualPath bool) ([]byte, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, coinitApartmentThreaded)
	if hr == 0 || hr == 1 {
		defer procCoUninitialize.Call()
	}

	var target string
	var attrs uint32
	flags := uint32(shgfiIcon | shgfiLargeIcon)

	if useActualPath && path != "" {
		target = path
	} else if isDir {
		target = "folder"
		attrs = fileAttrDirectory
		flags |= shgfiUseFileAttributes
	} else {
		if ext == "" {
			target = "file"
		} else {
			target = "file" + ext
		}
		attrs = fileAttrNormal
		flags |= shgfiUseFileAttributes
	}

	ptr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return nil, err
	}
	var shfi shFileInfoW
	r, _, _ := procSHGetFileInfoW.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(attrs),
		uintptr(unsafe.Pointer(&shfi)),
		unsafe.Sizeof(shfi),
		uintptr(flags),
	)
	if r == 0 || shfi.HIcon == 0 {
		return nil, windows.ERROR_FILE_NOT_FOUND
	}
	defer procDestroyIcon.Call(uintptr(shfi.HIcon))

	return hiconToPNG(shfi.HIcon, 32, 32)
}

func hiconToPNG(hIcon windows.Handle, width, height int) ([]byte, error) {
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return nil, windows.ERROR_INVALID_HANDLE
	}
	defer procReleaseDC.Call(0, screenDC)

	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return nil, windows.ERROR_INVALID_HANDLE
	}
	defer procDeleteDC.Call(memDC)

	var bmi bitmapInfo
	bmi.BmiHeader = bitmapInfoHeader{
		BiSize:        uint32(unsafe.Sizeof(bmi.BmiHeader)),
		BiWidth:       int32(width),
		BiHeight:      -int32(height), // top-down DIB
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: biRGB,
	}

	var bitsPtr unsafe.Pointer
	hBmp, _, _ := procCreateDIBSection.Call(
		memDC,
		uintptr(unsafe.Pointer(&bmi)),
		0,
		uintptr(unsafe.Pointer(&bitsPtr)),
		0,
		0,
	)
	if hBmp == 0 || bitsPtr == nil {
		return nil, windows.ERROR_OUTOFMEMORY
	}
	defer procDeleteObject.Call(hBmp)

	oldBmp, _, _ := procSelectObject.Call(memDC, hBmp)
	defer procSelectObject.Call(memDC, oldBmp)

	pixelCount := width * height * 4
	pix := unsafe.Slice((*byte)(bitsPtr), pixelCount)
	for i := range pix {
		pix[i] = 0
	}

	procDrawIconEx.Call(
		memDC,
		0,
		0,
		uintptr(hIcon),
		uintptr(width),
		uintptr(height),
		0,
		0,
		uintptr(diNormal),
	)

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	hasAlpha := false
	for i := 0; i < width*height; i++ {
		if pix[i*4+3] != 0 {
			hasAlpha = true
			break
		}
	}
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			off := (y*width + x) * 4
			b := pix[off+0]
			g := pix[off+1]
			r := pix[off+2]
			a := pix[off+3]
			if !hasAlpha && (r != 0 || g != 0 || b != 0) {
				a = 255
			}
			// Convert premultiplied BGRA from DrawIconEx to NRGBA.
			if a > 0 && a < 255 {
				r = uint8(minInt(255, int(r)*255/int(a)))
				g = uint8(minInt(255, int(g)*255/int(a)))
				b = uint8(minInt(255, int(b)*255/int(a)))
			}
			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: a})
		}
	}

	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func renderFallbackIconPNG(isDir bool) []byte {
	const w, h = 32, 32
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	fill := color.NRGBA{R: 251, G: 152, B: 192, A: 235}
	if !isDir {
		fill = color.NRGBA{R: 230, G: 116, B: 160, A: 220}
	}
	for y := 6; y < 26; y++ {
		for x := 6; x < 26; x++ {
			img.SetNRGBA(x, y, fill)
		}
	}
	var out bytes.Buffer
	_ = png.Encode(&out, img)
	return out.Bytes()
}

// CreateSakuraHICON renders KoiFind's 5-petal KoiMoe sakura blossom as a native Win32 HICON.
func CreateSakuraHICON(size int) windows.Handle {
	if size <= 0 {
		size = 32
	}
	img := renderSakuraLogoImage(size)

	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return 0
	}
	defer procReleaseDC.Call(0, screenDC)

	var bmi bitmapInfo
	bmi.BmiHeader = bitmapInfoHeader{
		BiSize:        uint32(unsafe.Sizeof(bmi.BmiHeader)),
		BiWidth:       int32(size),
		BiHeight:      -int32(size),
		BiPlanes:      1,
		BiBitCount:    32,
		BiCompression: biRGB,
	}
	var bitsPtr unsafe.Pointer
	hColor, _, _ := procCreateDIBSection.Call(screenDC, uintptr(unsafe.Pointer(&bmi)), 0, uintptr(unsafe.Pointer(&bitsPtr)), 0, 0)
	if hColor == 0 || bitsPtr == nil {
		return 0
	}
	defer procDeleteObject.Call(hColor)

	pix := unsafe.Slice((*byte)(bitsPtr), size*size*4)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			c := img.NRGBAAt(x, y)
			off := (y*size + x) * 4
			pix[off+0] = c.B
			pix[off+1] = c.G
			pix[off+2] = c.R
			pix[off+3] = c.A
		}
	}

	// Empty 1-bpp mask (alpha channel controls transparency).
	maskBytes := make([]byte, ((size+31)/32)*4*size)
	hMask, _, _ := modGdi32.NewProc("CreateBitmap").Call(uintptr(size), uintptr(size), 1, 1, uintptr(unsafe.Pointer(&maskBytes[0])))
	if hMask == 0 {
		return 0
	}
	defer procDeleteObject.Call(hMask)

	ii := iconInfo{
		FIcon:    1,
		HbmMask:  windows.Handle(hMask),
		HbmColor: windows.Handle(hColor),
	}
	hIcon, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	return windows.Handle(hIcon)
}

func renderSakuraLogoImage(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	cx := float64(size) / 2.0
	cy := float64(size) / 2.0
	radius := float64(size) * 0.43

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			// 2x2 supersampling for silky anti-aliased edges
			var sumR, sumG, sumB, sumA float64
			for sy := 0; sy < 2; sy++ {
				for sx := 0; sx < 2; sx++ {
					px := float64(x) + (float64(sx)+0.5)*0.5 - cx
					py := float64(y) + (float64(sy)+0.5)*0.5 - cy
					r := math.Hypot(px, py)
					theta := math.Atan2(py, px)

					// 5-petal sakura polar curve with subtle notch at petal tips.
					sector := math.Mod(theta+math.Pi/2+2*math.Pi, 2*math.Pi/5) - math.Pi/5
					petalShape := 0.54 + 0.46*math.Cos(2.5*sector)
					notch := 1.0 - 0.14*math.Exp(-math.Pow(sector/0.11, 2))
					outer := radius * petalShape * notch

					if r <= radius*0.18 {
						// Rose-gold pistil center
						sumR += 230
						sumG += 116
						sumB += 160
						sumA += 255
					} else if r <= outer {
						// Soft white-to-sakura-pink radial gradient
						t := r / math.Max(outer, 1.0)
						pr := 255.0*(1-t*0.85) + 251.0*(t*0.85)
						pg := 240.0*(1-t*0.85) + 152.0*(t*0.85)
						pb := 247.0*(1-t*0.85) + 192.0*(t*0.85)
						if t > 0.84 {
							// Delicate sakura rose rim
							pr = 238
							pg = 132
							pb = 176
						}
						sumR += pr
						sumG += pg
						sumB += pb
						sumA += 252
					}
				}
			}
			a := uint8(math.Round(sumA / 4.0))
			if a > 0 {
				img.SetNRGBA(x, y, color.NRGBA{
					R: uint8(math.Round(sumR / 4.0)),
					G: uint8(math.Round(sumG / 4.0)),
					B: uint8(math.Round(sumB / 4.0)),
					A: a,
				})
			}
		}
	}
	return img
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
