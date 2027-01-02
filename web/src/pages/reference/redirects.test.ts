import { execFile, spawnSync } from "node:child_process"
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { createServer } from "node:http"
import type { AddressInfo } from "node:net"
import { promisify } from "node:util"
import { expect, it } from "vitest"

import { example, type Protocol } from "./examples"

const base = "https://gateway.invalid"
const protocols: [Protocol, string, string][] = [
  ["openai-chat", "/v1/chat/completions", "Authorization"],
  ["openai-responses", "/v1/responses", "Authorization"],
  ["anthropic", "/v1/messages", "x-api-key"],
  ["gemini", "/v1beta/models/team/text:generateContent", "x-goog-api-key"],
]

// Run the real snippets against stand-ins for the official clients. Each
// stand-in records how the client was built and every call made through it.
const simulate = `
import json, sys, types

class Recorder:
    def __init__(self, path=""):
        self.path = path
    def __getattr__(self, name):
        return Recorder(self.path + "." + name)
    def __getitem__(self, index):
        return self
    def __call__(self, **args):
        calls.append([self.path, args])
        return self
    def __str__(self):
        return "reply"

def client(**options):
    built.append(options)
    return Recorder()

def module(name, **members):
    sys.modules[name] = types.ModuleType(name)
    sys.modules[name].__dict__.update(members)

module("httpx", Client=lambda **options: options)
module("openai", OpenAI=client)
module("anthropic", Anthropic=client)
module("google", genai=types.SimpleNamespace(Client=client))
runs = []
for source in json.load(sys.stdin):
    built, calls = [], []
    exec(source, {})
    runs.append([built, calls])
print(json.dumps(runs), file=sys.stderr)
`

it("runs every Python example as one call without redirects or retries", () => {
  const snippets = protocols.map(([protocol]) => example(base, protocol, "team/text", "python", "Hello"))
  const result = spawnSync("python3", ["-I", "-c", simulate], {
    input: JSON.stringify(snippets), env: { TOLLARCH_API_KEY: "fixture-key" }, encoding: "utf8", timeout: 5000,
  })
  expect(result.status, result.stderr || result.error?.message).toBe(0)
  expect(result.stdout.trim().split("\n")).toEqual(Array(protocols.length).fill("reply"))
  const once = { api_key: "fixture-key", max_retries: 0, http_client: { follow_redirects: false } }
  const messages = [{ role: "user", content: "Hello" }]
  const model = "team/text"
  expect(JSON.parse(result.stderr)).toEqual([
    [[{ ...once, base_url: base + "/v1" }], [[".chat.completions.create", { model, messages, max_tokens: 256 }]]],
    [[{ ...once, base_url: base + "/v1" }], [[".responses.create", { model, input: "Hello", max_output_tokens: 256, store: false }]]],
    [[{ ...once, base_url: base }], [[".messages.create", { model, messages, max_tokens: 256 }]]],
    [[{
      api_key: "fixture-key",
      http_options: { base_url: base, api_version: "v1beta", client_args: { follow_redirects: false }, retry_options: { attempts: 1 } },
    }], [[".models.generate_content", { model, contents: "Hello", config: { max_output_tokens: 256 } }]]],
  ])
})

it("runs every cURL example once, even when ~/.curlrc asks to follow redirects and retry", async () => {
  const home = mkdtempSync(join(tmpdir(), "curlrc-"))
  writeFileSync(join(home, ".curlrc"), "location\nretry = 3\nretry-all-errors\n")
  const requests: [string, string | undefined, unknown][] = []
  let status = 200
  let header = ""
  const server = createServer((request, response) => {
    let body = ""
    request.on("data", (part) => { body += part })
    request.on("end", () => {
      requests.push([request.method + " " + request.url, request.headers[header] as string, JSON.parse(body)])
      response.writeHead(status, { Location: "/collect", "Retry-After": "0" }).end("{}")
    })
  })
  await new Promise<void>((ready) => server.listen(0, "127.0.0.1", ready))
  try {
    const origin = "http://127.0.0.1:" + (server.address() as AddressInfo).port
    for (const [protocol, path, name] of protocols) {
      header = name.toLowerCase()
      for (status of [200, 301, 302, 307, 308, 429, 503]) {
        requests.length = 0
        await promisify(execFile)("bash", ["-c", example(origin, protocol, "team/text", "curl", "Hello")], {
          env: { PATH: process.env.PATH, HOME: home, TOLLARCH_API_KEY: "fixture-key" }, timeout: 5000,
        })
        expect(requests, `${protocol} ${status}`).toEqual([
          ["POST " + path, (name === "Authorization" ? "Bearer " : "") + "fixture-key", expect.any(Object)],
        ])
      }
    }
  } finally {
    server.close()
    rmSync(home, { recursive: true })
  }
}, 20000)

it("runs every TypeScript example once without following redirects or retrying", async () => {
  const dir = mkdtempSync(join(tmpdir(), "example-"))
  const file = join(dir, "example.mts")
  const requests: unknown[] = []
  const prompt = 'Hello "你好" \n${neverExecute()}'
  let status = 200
  const server = createServer((req, res) => {
    let body = ""
    req.setEncoding("utf8")
    req.on("data", chunk => { body += chunk })
    req.on("end", () => {
      requests.push([req.method, req.url, req.headers, JSON.parse(body)])
      res.writeHead(status, { Location: "/redirect", "Retry-After": "0" }).end('{"result":"ok"}')
    })
  })
  await new Promise<void>(ready => server.listen(0, "127.0.0.1", ready))
  try {
    const origin = "http://127.0.0.1:" + (server.address() as AddressInfo).port
    const messages = [{ role: "user", content: prompt }]
    const model = "team/text"
    for (const [protocol, path, header] of protocols) {
      const source = example(origin, protocol, model, "typescript", prompt)
      expect(source).toContain("TOLLARCH_API_KEY")
      writeFileSync(file, source)
      const headers: Record<string, string> = {
        "content-type": "application/json",
        [header.toLowerCase()]: (header === "Authorization" ? "Bearer " : "") + "fixture-key",
      }
      if (protocol === "anthropic") headers["anthropic-version"] = "2023-06-01"
      const body = protocol === "gemini"
        ? { contents: [{ role: "user", parts: [{ text: prompt }] }], generationConfig: { maxOutputTokens: 256 } }
        : protocol === "openai-responses" ? { model, input: prompt, max_output_tokens: 256, store: false }
          : { model, messages, max_tokens: 256 }
      for (status of [200, 307, 503]) {
        requests.length = 0
        const run = promisify(execFile)(process.execPath, ["--experimental-strip-types", file], {
          env: { TOLLARCH_API_KEY: "fixture-key" }, timeout: 10000,
        })
        if (status === 200) expect((await run).stdout).toContain("ok")
        else await expect(run).rejects.toThrow()
        expect(requests).toEqual([["POST", path, expect.objectContaining(headers), body]])
      }
    }
  } finally {
    server.close()
    rmSync(dir, { recursive: true })
  }
}, 60000)

it("keeps redirects and retries off for PowerShell", () => {
  for (const [protocol] of protocols) {
    const snippet = example(base, protocol, "team/text", "powershell", "Hello")
    expect(snippet).toContain("-MaximumRedirection 0 -ErrorAction Stop")
    expect(snippet).not.toContain("-MaximumRetryCount")
  }
})
