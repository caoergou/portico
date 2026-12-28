import { join } from "node:path"
import { expect, it } from "vitest"
import { read, walk, webRoot } from "./source"

it("keeps versioned model examples out of the console, including translated and JSON samples", () => {
  const versioned = /\b(?:gpt|claude|deepseek|qwen|qwq|doubao|gemini|llama|glm|kimi|minimax|grok|mistral|codestral|hunyuan|nova|command|step|text-embedding)(?:[-_. ][a-z]+)*[-_. ]?[vrkm]?\d/i
  for (const name of ["claude-sonnet-4-6", "DeepSeek-V3.2", "qwen3.5-plus", "doubao-seed-2-1-pro-260915", "GPT-5.4", "Kimi K2"]) {
    expect(name).toMatch(versioned)
  }
  expect("deepseek-harness").not.toMatch(versioned)
  const files = walk(join(webRoot, "src"), name => !/\.(test|spec)\./.test(name))
  expect(files.filter(file => !/\/(test|testdata|__tests__)\//.test(file) && versioned.test(read(file)))).toEqual([])
})
