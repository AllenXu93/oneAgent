import { chatModel } from '../src/model-file.js'

export const call = (name, args = {}, id = name) => ({
  type: 'function',
  id,
  function: { name, arguments: JSON.stringify(args) },
})
export const tail = (req) => {
  const value = req.messages.findLast(
    (m) => m.role === 'user' && JSON.stringify(m.content).includes('currentUser'),
  ).content
  return JSON.parse(typeof value === 'string' ? value : value[0].text)
}
export function simulated(next) {
  return chatModel({ key: 'offline', model: 'local', url: 'https://mock.invalid/v1' }, async (_, req) => {
    const response = await next(JSON.parse(req.body))
    const delta = Array.isArray(response)
      ? { tool_calls: response.map((v, index) => ({ ...v, index })) }
      : { content: response }
    const chunk = {
      id: 'test',
      object: 'chat.completion.chunk',
      model: 'local',
      choices: [
        {
          index: 0,
          delta: { role: 'assistant', ...delta },
          finish_reason: delta.tool_calls ? 'tool_calls' : 'stop',
        },
      ],
    }
    return new Response('data: ' + JSON.stringify(chunk) + '\n\ndata: [DONE]\n\n', {
      headers: { 'content-type': 'text/event-stream' },
    })
  })
}
