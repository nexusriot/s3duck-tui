module github.com/nexusriot/s3duck-tui

go 1.27.0

toolchain go1.27.5

require (
	github.com/atotto/clipboard v0.1.4
	github.com/aws/aws-sdk-go-v2 v1.51.5
	github.com/aws/aws-sdk-go-v2/config v1.34.6
	github.com/aws/aws-sdk-go-v2/credentials v1.22.6
	github.com/aws/aws-sdk-go-v2/feature/s3/manager v1.23.45
	github.com/aws/aws-sdk-go-v2/service/s3 v1.119.6
	github.com/aws/aws-sdk-go-v2/service/sts v1.57.6
	github.com/aws/smithy-go v1.34.0
	github.com/dustin/go-humanize v1.1.0
	github.com/gdamore/tcell/v2 v2.13.10
	github.com/klauspost/compress v1.21.0
	github.com/mattn/go-runewidth v0.0.34
	github.com/rivo/tview v0.42.0
	golang.org/x/image v0.49.0
	golang.org/x/sys v0.51.0
	golang.org/x/term v0.49.0
	rsc.io/qr v0.2.0
)

require (
	github.com/BurntSushi/toml v1.6.0 // indirect
	github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream v1.8.4 // indirect
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.20 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.23 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.23 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.23 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.34 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/checksum v1.11.24 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.23 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/s3shared v1.21.5 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.16.6 // indirect
	github.com/aws/aws-sdk-go-v2/service/sso v1.41.6 // indirect
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.46.6 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/gdamore/encoding v1.0.1 // indirect
	github.com/lucasb-eyer/go-colorful v1.5.0 // indirect
	github.com/rivo/uniseg v0.4.7 // indirect
	golang.org/x/exp/typeparams v0.0.0-20261221221335-b60be12c2001 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
	honnef.co/go/tools v0.8.2 // indirect
)

tool honnef.co/go/tools/cmd/staticcheck
