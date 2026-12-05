package mailer

import _ "embed"

// LogoCID is the Content-ID of the mark embedded in every report. The HTML
// body references it as "cid:" + LogoCID, which is the one way of putting a
// picture into a mail that neither depends on a server being reachable nor is
// blocked by the usual "do not load remote images" setting.
const LogoCID = "github-backup-mark"

// logoPNG is the GitHub mark, dark on transparent, at three times its display
// size so it stays sharp on a high-resolution screen.
//
//go:embed assets/github-mark.png
var logoPNG []byte
