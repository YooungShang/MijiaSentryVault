// G1 QR login: no password, no SMS. Uses the same Xiaomi QR flow as the Mi Home
// app / homebridge plugin (MIT xiaomi-client-api). Saves the QR locally, waits
// for confirmation, then exports a camwatch-compatible session and lists devices.
import { writeFileSync, mkdirSync } from 'node:fs'
import { XiaomiCloud } from '../homebridge-xiaomi-camera-main/packages/xiaomi-client-api/cloud.ts'

const outDir = new URL('./data/', import.meta.url)
mkdirSync(outDir, { recursive: true })
const qrPath = new URL('./data/xiaomi-qr.png', import.meta.url)
const sessionPath = new URL('./data/session.json', import.meta.url)

const cloud = new XiaomiCloud()
console.log('Requesting Xiaomi QR login code...')
const { image, timeoutSeconds, wait } = await cloud.startQrLogin()
writeFileSync(qrPath, image)
console.log(`QR saved: ${qrPath.pathname}`)
console.log(`Scan it with the Mi Home app (account that has the camera) and confirm. Timeout: ${timeoutSeconds}s.`)
console.log('Waiting for confirmation...')

await wait()
const { userId, passToken } = cloud.userToken()
console.log(`Login confirmed. userId_len=${String(userId).length}`)

const devices = await cloud.getDevices('cn')
const cams = devices.filter((d) => /\.(camera|cateye|feeder)\./.test(d.model))
for (const d of cams) console.log(`region=cn did=${d.did} model=${d.model} name=${JSON.stringify(d.name)} online=${d.isOnline}`)
console.log(`devices=${devices.length} cameras=${cams.length}`)

const cookies = String(cloud['cookies'] ?? '')
const cUserId = cookies.split(';').map((s) => s.trim()).find((s) => s.startsWith('cUserId='))?.slice(8) ?? ''
const serviceToken = String(cloud['serviceToken'] ?? '')
const secBuf = cloud['ssecurity']
const ssecurity = Buffer.isBuffer(secBuf) ? secBuf.toString('base64') : String(secBuf ?? '')
console.log(`Session fields: cUserId_len=${cUserId.length} serviceToken_len=${serviceToken.length} ssecurity_len=${ssecurity.length}`)
if (cUserId && serviceToken && ssecurity) {
  const session = { userId: String(userId), cUserId, passToken, serviceToken, ssecurity, cookies, sid: 'xiaomiio', updatedAt: new Date().toISOString() }
  writeFileSync(sessionPath, JSON.stringify(session, null, 2) + '\n', { mode: 0o600 })
  console.log(`session written: ${sessionPath.pathname}`)
  console.log('Send only the device line(s), not any token.')
} else {
  console.log('Session export incomplete; device line still useful. Do not send tokens.')
}
process.exit(0)
