package notifier

import "strings"

// ToastScript returns the PowerShell script used by the Windows toast backend.
// It reads the notification fields from the environment so arbitrary user text
// never reaches the command line.
func ToastScript() string {
	return strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		"$title = $env:LANN_TITLE",
		"$body = $env:LANN_BODY",
		"[Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] | Out-Null",
		"[Windows.Data.Xml.Dom.XmlDocument, Windows.Data.Xml.Dom.XmlDocument, ContentType = WindowsRuntime] | Out-Null",
		"$xmlText = '<toast><visual><binding template=''ToastGeneric''><text>' + $title + '</text><text>' + $body + '</text></binding></visual></toast>'",
		"$xml = New-Object Windows.Data.Xml.Dom.XmlDocument",
		"$xml.LoadXml($xmlText)",
		"$toast = [Windows.UI.Notifications.ToastNotification]::new($xml)",
		"[Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('Lann.Notify').Show($toast)",
	}, "\n") + "\n"
}

// xmlEscape escapes text embedded in the toast XML.
func xmlEscape(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
