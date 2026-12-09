import { closeSync, writeSync } from 'node:fs'
import { createServer } from 'vite'

const port = Number(process.argv[1])
const server = await createServer({ server: { host: '127.0.0.1', port, strictPort: true } })
const readiness = 3
let portInUse = false
const onError = (error) => { portInUse = error.code === 'EADDRINUSE' }
server.httpServer?.on('error', onError)
try {
  await server.listen()
} catch (error) {
  if (portInUse) writeSync(readiness, 'B')
  throw error
} finally {
  server.httpServer?.off('error', onError)
}

const address = server.httpServer?.address()
if (address?.address !== '127.0.0.1' || address.port !== port) {
  throw new Error(`Vite did not bind to 127.0.0.1:${port}`)
}
server.printUrls()
writeSync(readiness, 'R')
closeSync(readiness)
