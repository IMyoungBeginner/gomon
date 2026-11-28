// Package web 通过 go:embed 将前端资源打包进二进制，部署时无需额外文件。
package web

import "embed"

//go:embed layout.html login.html index.html app.js style.css docker.html docker.js apps.html apps.js network.html network.js alerts.html alerts.js trend.html trend.js probes.html probes.js logs.html logs.js realtime.js
var FS embed.FS
