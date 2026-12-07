// Package web 通过 go:embed 将前端资源打包进二进制，部署时无需额外文件。
package web

import "embed"

//go:embed layout.html login.html login.js index.html app.js style.css docker.html docker.js easytier.html easytier.js network.html network.js alerts.html alerts.js trend.html trend.js probes.html probes.js logs.html logs.js files.html files.js realtime.js
var FS embed.FS
