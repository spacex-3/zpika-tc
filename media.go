package main

import (
	"bytes"
	"errors"
	"strings"
)

var mediaExtensions = map[string]string{
	".jpg": "image", ".jpeg": "image", ".png": "image", ".gif": "image", ".webp": "image", ".avif": "image", ".heic": "image", ".heif": "image",
	".mp4": "video", ".mov": "video", ".m4v": "video", ".webm": "video-or-audio", ".mpeg": "video", ".mpg": "video",
	".mp3": "audio", ".wav": "audio", ".ogg": "audio", ".m4a": "audio", ".aac": "audio", ".flac": "audio",
}

func validateMedia(extension, declaredType string, prefix []byte) (string, error) {
	family, ok := mediaExtensions[extension]
	if !ok {
		return "", errors.New("仅支持常见图片、视频和音频格式")
	}
	declared := mediaType(declaredType)
	if declared != "" && declared != "application/octet-stream" {
		declaredFamily, _, found := strings.Cut(declared, "/")
		if !found || (family != declaredFamily && !(family == "video-or-audio" && (declaredFamily == "video" || declaredFamily == "audio"))) {
			return "", errors.New("文件格式与内容类型不一致")
		}
	}
	detected, detectedFamily := detectMedia(prefix, extension)
	if detected == "" || (family != detectedFamily && !(family == "video-or-audio" && (detectedFamily == "video" || detectedFamily == "audio"))) {
		return "", errors.New("文件内容不是受支持的媒体格式")
	}
	if extension == ".webm" && detected == "video/webm" && declared == "audio/webm" {
		return "audio/webm", nil
	}
	if !strings.Contains(extensionsByType[detected], "|"+extension+"|") {
		return "", errors.New("文件内容与扩展名不一致")
	}
	return detected, nil
}

func detectMedia(data []byte, extension string) (string, string) {
	switch {
	case len(data) >= 3 && bytes.Equal(data[:3], []byte{0xff, 0xd8, 0xff}):
		return "image/jpeg", "image"
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}):
		return "image/png", "image"
	case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
		return "image/gif", "image"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp", "image"
	case len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")):
		brand := string(data[8:12])
		switch {
		case strings.HasPrefix(brand, "avi") || brand == "mif1":
			return "image/avif", "image"
		case strings.HasPrefix(brand, "hei") || brand == "heix" || brand == "hevc":
			return "image/heic", "image"
		case extension == ".m4a":
			return "audio/mp4", "audio"
		case extension == ".mov":
			return "video/quicktime", "video"
		default:
			return "video/mp4", "video"
		}
	case len(data) >= 4 && bytes.Equal(data[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}):

		return "video/webm", "video"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE")):
		return "audio/wav", "audio"
	case len(data) >= 4 && bytes.Equal(data[:4], []byte("OggS")):
		return "audio/ogg", "audio"
	case len(data) >= 4 && bytes.Equal(data[:4], []byte("fLaC")):
		return "audio/flac", "audio"
	case len(data) >= 3 && bytes.Equal(data[:3], []byte("ID3")):
		return "audio/mpeg", "audio"
	case len(data) >= 2 && data[0] == 0xff && data[1]&0xe0 == 0xe0:
		if extension == ".aac" {
			return "audio/aac", "audio"
		}
		return "audio/mpeg", "audio"
	case len(data) >= 4 && data[0] == 0x00 && data[1] == 0x00 && data[2] == 0x01 && (data[3] == 0xba || data[3] == 0xb3):
		return "video/mpeg", "video"
	default:
		return "", ""
	}
}

var extensionsByType = map[string]string{
	"image/jpeg": "|.jpg|.jpeg|", "image/png": "|.png|", "image/webp": "|.webp|", "image/gif": "|.gif|",
	"image/avif": "|.avif|", "image/heic": "|.heic|.heif|",
	"audio/wav": "|.wav|", "audio/mpeg": "|.mp3|", "audio/aac": "|.aac|", "audio/flac": "|.flac|", "audio/ogg": "|.ogg|", "audio/mp4": "|.m4a|",
	"video/mp4": "|.mp4|.m4v|", "video/quicktime": "|.mov|", "video/webm": "|.webm|", "video/mpeg": "|.mpg|.mpeg|",
}

func mimeForExtension(ext string) string {
	for kind, extensions := range extensionsByType {
		if strings.Contains(extensions, "|"+ext+"|") {
			return kind
		}
	}
	return ""
}
