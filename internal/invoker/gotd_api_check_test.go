package invoker

import (
	"testing"

	"github.com/gotd/td/constant"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/tg"
)

// TestGotdV0179APICompatibility serves as our Phase-0 compile-time verification gate
// confirming constant.TDLibPeerID, tg, downloader, auth (SRP), and auth/qrlogin APIs
// in github.com/gotd/td v0.179.0 compile cleanly with CGO_ENABLED=0 on Windows.
func TestGotdV0179APICompatibility(t *testing.T) {
	// 1. constant.TDLibPeerID
	var pid constant.TDLibPeerID
	pid.Channel(1849201123)
	if !pid.IsChannel() || pid.ToPlain() != 1849201123 {
		t.Fatalf("unexpected TDLibPeerID channel behavior: %d", pid)
	}

	// 2. tg.DialogFilter.Title is tg.TextWithEntities
	df := &tg.DialogFilter{
		ID:    2,
		Title: tg.TextWithEntities{Text: "AI Research"},
	}
	if df.GetTitle().Text != "AI Research" {
		t.Fatalf("unexpected DialogFilter title: %+v", df.GetTitle())
	}

	// 3. telegram/downloader builder & FileReferenceError helper
	dl := downloader.NewDownloader()
	if dl == nil {
		t.Fatalf("NewDownloader returned nil")
	}
	_ = downloader.IsFileReferenceError

	// 4. telegram/auth SRP password hash helper & qrlogin constructor
	_ = auth.PasswordHashFor
	var _ *qrlogin.MigrationNeededError
	_ = qrlogin.NewQR
	_ = qrlogin.OnLoginToken
}
