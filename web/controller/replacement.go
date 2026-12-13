package controller

import (
	"bytes"
	"github.com/gin-gonic/gin"
	"io"
	"net/http"
	"x-ui/util/json_util"
)

func completeReplacement(c *gin.Context) bool {
	keys := []string{"version", "protocol", "port", "enable", "remark", "total", "expiryTime", "listen", "settings", "streamSettings", "sniffing"}
	if c.ContentType() == "application/json" {
		data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<20))
		if err != nil {
			return false
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(data))
		fields, err := json_util.Object(data)
		if err != nil {
			return false
		}
		for _, k := range keys {
			if len(fields[k]) == 0 || string(fields[k]) == "null" {
				return false
			}
		}
		return true
	}
	if c.ContentType() != "application/x-www-form-urlencoded" || c.Request.ParseForm() != nil {
		return false
	}
	for _, k := range keys {
		if len(c.Request.PostForm[k]) != 1 || c.Request.URL.Query().Has(k) {
			return false
		}
	}
	return true
}
