package main

import (
	"net/http"

	qrcode "github.com/skip2/go-qrcode"
)

// GET /api/qr?text=… — картинка QR-кода. Рисуем на своём сервере, а не на чужом сайте:
// так QR работает даже без интернета (ноутбук и телефоны в одной сети Wi-Fi).
func qrImage(w http.ResponseWriter, r *http.Request) {
	text := r.URL.Query().Get("text")
	if text == "" || len(text) > 300 {
		http.Error(w, "нужен text до 300 символов", http.StatusBadRequest) // 400
		return
	}
	png, err := qrcode.Encode(text, qrcode.Medium, 512)
	if err != nil {
		http.Error(w, "не получилось нарисовать QR", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=3600")
	w.Write(png)
}
