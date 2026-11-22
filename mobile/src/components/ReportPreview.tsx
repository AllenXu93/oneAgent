import { WebView } from 'react-native-webview'

const policy = "default-src 'none'; img-src data:; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'"
const origin = 'https://oneagent-report.invalid/'

export function ReportPreview({ html, background }: { html: string; background: string }) {
  // Apply the policy before any report-provided markup. The report has its
  // own origin, no credentials or JavaScript, and cannot navigate the app.
  const page = '<!doctype html><meta http-equiv="Content-Security-Policy" content="' + policy +
    '"><meta name="viewport" content="width=device-width,initial-scale=1">' + html
  return <WebView
    source={{ html: page, baseUrl: origin }}
    originWhitelist={['*']}
    onShouldStartLoadWithRequest={request => request.url === 'about:blank' || request.url === origin}
    javaScriptEnabled={false}
    domStorageEnabled={false}
    mixedContentMode="never"
    sharedCookiesEnabled={false}
    thirdPartyCookiesEnabled={false}
    incognito
    allowFileAccess={false}
    allowFileAccessFromFileURLs={false}
    allowUniversalAccessFromFileURLs={false}
    setSupportMultipleWindows={false}
    style={{ flex: 1, backgroundColor: background }}
  />
}
