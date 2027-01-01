package notify

// The compatibility shims below let Qinglong-style scripts that call
// `from notify import send` (Python) or `require('./sendNotify')` (Node.js)
// push messages through the panel's own notification channels during a Run.
// They only read two environment variables injected by the runner
// (FLS_NOTIFY_URL / FLS_NOTIFY_TOKEN) and never contain bot tokens or channel
// configuration. Nothing is written into the user's script repository.

const NotifyPy = `# fls-go Qinglong notify.py compatibility shim.
# Injected through PYTHONPATH for panel Run tasks. Calls the authenticated
# internal endpoint with the per-Run token in the environment and never stores
# or prints notification credentials.
import json
import os
import urllib.error
import urllib.request


def _fls_send(title, content):
    url = os.environ.get("FLS_NOTIFY_URL", "")
    token = os.environ.get("FLS_NOTIFY_TOKEN", "")
    if not url or not token:
        print("[fls-go] notify skipped: not started by a panel task run")
        return False
    payload = json.dumps({
        "title": "" if title is None else str(title),
        "content": "" if content is None else str(content),
    }).encode("utf-8")
    request = urllib.request.Request(
        url,
        data=payload,
        headers={
            "Content-Type": "application/json",
            "Authorization": "Bearer " + token,
        },
        method="POST",
    )
    # The panel endpoint is loopback; a task proxy must never swallow it.
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(request, timeout=15) as response:
            response.read()
        print("[fls-go] notification queued")
        return True
    except urllib.error.HTTPError as error:
        detail = ""
        try:
            body = json.loads(error.read(1024))
            detail = str((body or {}).get("error", {}).get("message", ""))[:200]
        except Exception:
            detail = ""
        suffix = (" " + detail) if detail else ""
        print("[fls-go] notification failed: HTTP %d%s" % (error.code, suffix))
        return False
    except Exception as error:
        print("[fls-go] notification failed: " + str(error)[:200])
        return False


def send(title, content="", *args, **kwargs):
    """Qinglong-compatible entry point: send(title, content)."""
    if content is None or not str(content).strip():
        print("[fls-go] notify skipped: empty content")
        return False
    return _fls_send(title, content)
`

const SendNotifyJS = `// fls-go Qinglong sendNotify.js compatibility shim.
// Injected with NODE_OPTIONS --require so relative require('./sendNotify')
// resolves here when the repository does not ship its own copy. It posts to the
// authenticated internal endpoint with the per-Run token and never stores or
// prints notification credentials.
'use strict';
const http = require('node:http');
const https = require('node:https');

function post(url, token, title, content) {
  return new Promise((resolve) => {
    let parsed;
    try { parsed = new URL(url); } catch { resolve(false); return; }
    const transport = parsed.protocol === 'https:' ? https : http;
    const body = Buffer.from(JSON.stringify({
      title: title === undefined || title === null ? '' : String(title),
      content: content === undefined || content === null ? '' : String(content),
    }), 'utf8');
    const request = transport.request({
      hostname: parsed.hostname,
      port: parsed.port,
      path: parsed.pathname + parsed.search,
      method: 'POST',
      headers: {
        'Content-Type': 'application/json',
        'Content-Length': body.length,
        'Authorization': 'Bearer ' + token,
      },
      timeout: 15000,
    }, (response) => {
      response.resume();
      response.on('end', () => {
        if (response.statusCode >= 200 && response.statusCode < 300) {
          console.log('[fls-go] notification queued');
          resolve(true);
        } else {
          console.log('[fls-go] notification failed: HTTP ' + response.statusCode);
          resolve(false);
        }
      });
    });
    request.on('timeout', () => { request.destroy(); resolve(false); });
    request.on('error', (error) => {
      console.log('[fls-go] notification failed: ' + String(error && error.message || error).slice(0, 200));
      resolve(false);
    });
    request.end(body);
  });
}

async function sendNotify(text, desp = '', params = {}, author = '', strsummary = '') {
  if (desp === undefined || desp === null || String(desp).trim() === '') {
    console.log('[fls-go] notify skipped: empty content');
    return false;
  }
  const url = process.env.FLS_NOTIFY_URL || '';
  const token = process.env.FLS_NOTIFY_TOKEN || '';
  if (!url || !token) {
    console.log('[fls-go] notify skipped: not started by a panel task run');
    return false;
  }
  return post(url, token, text, desp);
}

// ccwav's sendNotify exposes a one-to-one variant; the panel has no per-account
// mapping, so it falls back to the same notification channels.
async function sendNotifybyWxPucher(text, desp = '', PtPin = '', author = '', strsummary = '') {
  return sendNotify(text, desp);
}

module.exports = { sendNotify, sendNotifybyWxPucher };
`

// BootstrapJS is loaded with NODE_OPTIONS=--require. It only answers requests
// the repository cannot resolve itself, so a script that ships its own
// sendNotify.js keeps using it.
const BootstrapJS = `'use strict';
const Module = require('node:module');
const path = require('node:path');
const original = Module._resolveFilename;
const shim = path.join(__dirname, 'sendNotify.js');
const name = /^(?:\.{1,2}\/)*(?:sendNotify|sendNotify\.js|notify|notify\.js)$/;
Module._resolveFilename = function (request, parent, isMain, options) {
  try {
    return original.call(this, request, parent, isMain, options);
  } catch (error) {
    if (error && error.code === 'MODULE_NOT_FOUND' && typeof request === 'string' && name.test(request)) {
      return shim;
    }
    throw error;
  }
};
`

// ShimFiles returns the compatibility files keyed by file name.
func ShimFiles() map[string]string {
	return map[string]string{
		"notify.py":            NotifyPy,
		"sendNotify.js":        SendNotifyJS,
		"notify-bootstrap.cjs": BootstrapJS,
	}
}
