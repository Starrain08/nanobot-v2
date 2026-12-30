module github.com/FloatTech/NanoBot/v2

go 1.26.1

require (
	github.com/FloatTech/AnimeAPI v1.7.1-0.20260408142737-1e9f2594e3cd
	github.com/FloatTech/floatbox v0.0.0-20261230082008-076855433e6a
	github.com/FloatTech/gg v1.1.4-0.20260404155637-671db2feeebb
	github.com/FloatTech/rendercard v0.2.4-0.20260404155919-1fede0bcd22b
	github.com/FloatTech/sqlite v1.7.2
	github.com/FloatTech/zbpctrl v1.7.1
	github.com/FloatTech/zbputils v1.7.2-0.20261230082520-1e690020c82e
	github.com/RomiChan/syncx v0.0.0-20240418144900-b7402ffdebc7
	github.com/RomiChan/websocket v1.4.3-0.20251002072000-d3eb41798438
	github.com/antchfx/htmlquery v1.3.7
	github.com/cloudflare/circl v1.6.5
	github.com/disintegration/imaging v1.6.2
	github.com/fumiama/cron v1.3.0
	github.com/fumiama/go-base16384 v1.7.1
	github.com/fumiama/jieba v0.0.0-20221203025406-36c17a10b565
	github.com/fumiama/slowdo v0.0.0-20241001074058-27c4fe5259a4
	github.com/golang/freetype v0.0.0-20170609003504-e2365dfdc4a0
	github.com/shirou/gopsutil/v4 v4.25.12
	github.com/sirupsen/logrus v1.10.2
	github.com/tidwall/gjson v1.22.3
	github.com/wcharczuk/go-chart/v2 v2.1.2
	github.com/wdvxdr1123/ZeroBot v1.8.3-0.20260407110317-d207de3b6c79
	golang.org/x/image v0.38.0
	golang.org/x/net v0.65.0
	gopkg.in/yaml.v3 v3.0.1
	gosuda.org/pqc v0.1.0
	modernc.org/sqlite v1.41.0
)

require (
	github.com/FloatTech/ttl v0.0.0-20260412050038-bd89b9d66fcd // indirect
	github.com/andybalholm/brotli v1.3.0 // indirect
	github.com/antchfx/xpath v1.3.9 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/ebitengine/purego v0.10.0 // indirect
	github.com/ericpauley/go-quantize v0.0.0-20200331213906-ae555eb2afa4 // indirect
	github.com/fumiama/go-registry v0.3.0 // indirect
	github.com/fumiama/go-simple-protobuf v0.2.0 // indirect
	github.com/fumiama/gofastTEA v0.1.3 // indirect
	github.com/fumiama/gozel v0.0.0-20260329105205-a95fde52433a // indirect
	github.com/fumiama/imgsz v0.0.4 // indirect
	github.com/fumiama/orbyte v0.0.0-20251002065953-3bb358367eb5 // indirect
	github.com/fumiama/terasu v1.1.0 // indirect
	github.com/go-ole/go-ole v1.2.6 // indirect
	github.com/golang/groupcache v0.0.0-20210331224755-41bb18bfe9da // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/lufia/plan9stats v0.0.0-20211012122336-39d0f177ccd0 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/pbnjay/memory v0.0.0-20210728143218-7b4eea64cf58 // indirect
	github.com/power-devops/perfstat v0.0.0-20240221224432-82ca36839d55 // indirect
	github.com/refraction-networking/utls v1.8.2 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/tidwall/match v1.2.3 // indirect
	github.com/tidwall/pretty v1.4.0 // indirect
	github.com/tklauser/go-sysconf v0.3.16 // indirect
	github.com/tklauser/numcpus v0.11.0 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	modernc.org/libc v1.67.1 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.11.0 // indirect
)

// The FloatTech stack opens driver "sqlite3"; the fumiama forks are the ones
// that register under that name (same replaces ZeroBot-Plugin / zbpctrl use).
replace modernc.org/sqlite => github.com/fumiama/sqlite3 v1.29.10-simp

replace modernc.org/libc => github.com/fumiama/libc v0.0.0-20240530081950-6f6d8586b5c5
