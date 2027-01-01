import type { QuickstartFormat as ApiFormat } from "@/lib/quickstart";

export type CodeLanguage = "curl" | "typescript" | "python";

type SnippetInput = {
  apiFormat: ApiFormat;
  language: CodeLanguage;
  model: string;
  baseUrl: string;
  stream: boolean;
};

export const API_KEY_ENV = "LLMIO_API_KEY";

export function buildSnippet({ apiFormat, language, model: name, baseUrl, stream }: SnippetInput): string {
  // Quoted string contents for JSON, Python and JS. Escape apostrophes too:
  // cURL wraps the entire payload in a single-quoted shell argument.
  const model = JSON.stringify(name).slice(1, -1).replaceAll("'", "\\u0027");
  const storyPrompt = "Write a short bedtime story about a unicorn.";
  const curlKey = `$${API_KEY_ENV}`;
  const typescriptKey = `process.env.${API_KEY_ENV} ?? ""`;
  const pythonKey = `os.environ["${API_KEY_ENV}"]`;

  if (apiFormat === "openai-decisions") {
    const input = "I was charged twice for one order.";
    const questions = [{ type: "predicate", name: "duplicate_charge", instructions: "Does this ticket report a duplicate charge?" }];
    const payload = JSON.stringify({ model: name, input, questions }, null, 2);
    if (language === "curl") {
      return `curl ${baseUrl}/decisions \\\n  -H "Authorization: Bearer ${curlKey}" \\\n  -H "Content-Type: application/json" \\\n  --data-binary @- <<'JSON'\n${payload}\nJSON`;
    }
    if (language === "python") {
      return `import os\nfrom openai import OpenAI\n\nclient = OpenAI(base_url=${JSON.stringify(baseUrl)}, api_key=${pythonKey})\nresult = client.decisions.create(**${payload})\nprint(result.answers)`;
    }
    return `import OpenAI from "openai";\n\nconst client = new OpenAI({ baseURL: ${JSON.stringify(baseUrl)}, apiKey: ${typescriptKey} });\nconst result = await client.decisions.create(${payload});\nconsole.log(result.answers);`;
  }

  if (apiFormat !== "google-generative") {
    const anthropic = apiFormat === "anthropic-messages";
    const chat = apiFormat === "openai-completions";
    const system = "You are a helpful assistant.";
    const method = chat ? "chat.completions" : "responses";
    const result = stream ? "stream" : "response";
    const systemMessage = `"role": "system", "content": "${system}"`;
    const userMessage = `"role": "user", "content": "${storyPrompt}"`;

    if (language === "curl") {
      const endpoint = anthropic ? "v1/messages" : method.replace(".", "/");
      const headers = anthropic
        ? [`x-api-key: ${curlKey}`, "anthropic-version: 2023-06-01"]
        : [`Authorization: Bearer ${curlKey}`];
      const input = chat || anthropic ? [
        `  "messages": [`,
        ...(chat ? [`    { ${systemMessage} },`] : []),
        `    { ${userMessage} }`,
        `  ]`,
      ] : [`  "input": "${storyPrompt}"`];
      return [
        `curl ${baseUrl}/${endpoint} \\`,
        `  -H "Content-Type: application/json" \\`,
        ...headers.map(header => `  -H "${header}" \\`),
        `  -d '{`,
        `  "model": "${model}",`,
        ...(anthropic ? [`  "max_tokens": 256,`] : []),
        ...(stream ? [`  "stream": true,`] : []),
        ...input,
        `}'`,
      ].join("\n");
    }

    const streamingMessages = anthropic && stream;
    const call = streamingMessages ? "messages.stream" : anthropic ? "messages.create" : `${method}.create`;
    if (language === "typescript") {
      const client = anthropic ? "Anthropic" : "OpenAI";
      const sdk = anthropic ? "@anthropic-ai/sdk" : "openai";
      const input = anthropic ? [
        `  messages: [{ role: "user", content: "${storyPrompt}" }],`,
      ] : chat ? [
        `  messages: [`,
        `    { role: "system", content: "${system}" },`,
        `    { role: "user", content: "${storyPrompt}" },`,
        `  ],`,
      ] : [`  input: "${storyPrompt}",`];
      const output = !stream ? `console.log(response);` : chat
        ? `for await (const chunk of stream) {
  process.stdout.write(chunk.choices[0]?.delta?.content ?? "");
}`
        : `for await (const event of stream) {
  if (${anthropic ? 'event.type === "content_block_delta" && event.delta.type === "text_delta"' : 'event.type === "response.output_text.delta"'}) {
    process.stdout.write(${anthropic ? "event.delta.text" : "event.delta"});
  }
}`;
      return [
        `import ${client} from "${sdk}";`,
        "",
        `const client = new ${client}({`,
        `  apiKey: ${typescriptKey},`,
        `  baseURL: "${baseUrl}",`,
        `});`,
        "",
        `const ${result} = ${streamingMessages ? "" : "await "}client.${call}({`,
        `  model: "${model}",`,
        ...(anthropic ? [`  max_tokens: 256,`] : stream ? [`  stream: true,`] : []),
        ...input,
        `});`,
        "",
        output,
      ].join("\n");
    }

    const input = anthropic ? [
      `    messages=[{${userMessage}}],`,
    ] : chat ? [
      `    messages=[`,
      `        {${systemMessage}},`,
      `        {${userMessage}},`,
      `    ],`,
    ] : [`    input="${storyPrompt}",`];
    const output = !stream ? "print(response)" : anthropic
      ? `    for text in stream.text_stream:
        print(text, end="", flush=True)`
      : chat ? `for chunk in stream:
    print(chunk.choices[0].delta.content or "", end="", flush=True)`
      : `for event in stream:
    if event.type == "response.output_text.delta":
        print(event.delta, end="", flush=True)`;
    return [
      `import os`,
      anthropic ? "import anthropic" : "from openai import OpenAI",
      "",
      `api_key = ${pythonKey}`,
      `client = ${anthropic ? "anthropic.Anthropic" : "OpenAI"}(api_key=api_key, base_url="${baseUrl}")`,
      "",
      `${streamingMessages ? "with" : `${result} =`} client.${call}(`,
      `    model="${model}",`,
      ...(anthropic ? [`    max_tokens=256,`] : stream ? [`    stream=True,`] : []),
      ...input,
      streamingMessages ? ") as stream:" : ")\n",
      output,
    ].join("\n");
  }

  // Gemini is routed by URL, not the body. Use the same explicit endpoint
  // in every language, without relying on an SDK's default Google host.
  const action = stream ? "streamGenerateContent?alt=sse" : "generateContent";
  const url = `${baseUrl}/models/${encodeURIComponent(name).replaceAll("'", "%27")}:${action}`;
  const body = JSON.stringify({ contents: [{ role: "user", parts: [{ text: storyPrompt }] }] }, null, 2);
  if (language === "curl") {
    return `curl '${url}' \\\n  -H "Content-Type: application/json" \\\n  -H "x-goog-api-key: ${curlKey}" \\\n  -d '${body}'`;
  }

  if (language === "typescript") {
    return [
      `const body = ${body};`,
      `const response = await fetch("${url}", {`,
      `  method: "POST",`,
      `  headers: { "Content-Type": "application/json", "x-goog-api-key": ${typescriptKey} },`,
      `  body: JSON.stringify(body),`,
      `});`,
      `if (!response.ok) throw new Error(await response.text());`,
      stream ? `if (response.body) {\n  for await (const chunk of response.body) process.stdout.write(chunk);\n}` : `console.log(await response.json());`,
    ].join("\n");
  }
  return [
    `import json, os`,
    `from urllib.request import Request, urlopen`,
    ``,
    `body = ${body}`,
    `request = Request("${url}", data=json.dumps(body).encode(),`,
    `                  headers={"Content-Type": "application/json", "x-goog-api-key": ${pythonKey}})`,
    `with urlopen(request) as response:`,
    stream ? `    for line in response:\n        print(line.decode(), end="", flush=True)` : `    print(json.load(response))`,
  ].join("\n");
}
