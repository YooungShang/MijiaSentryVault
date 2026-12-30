// G1 alternate login client: uses mirkokg/homebridge-xiaomi-camera's
// xiaomi-client-api (MIT, ported from go2rtc) and its SMS/captcha flow.
// On success: writes a camwatch-compatible session.json (never prints tokens)
// and lists devices in region cn.
import { writeFileSync, mkdirSync } from 'node:fs'
import { createInterface } from 'node:readline'
import { XiaomiCloud, LoginError } from '../homebridge-xiaomi-camera-main/packages/xiaomi-client-api/cloud.ts'

const outDir = new URL('./data/', import.meta.url)
mkdirSync(outDir, { recursive: true })
const rl = createInterface({ input: process.stdin, output: process.stdout, terminal: true })
let muted = false
const origWrite = rl._writeToOutput?.bind(rl)
rl._writeToOutput = (s) => { if (!muted || String(s).includes('\n')) origWrite?.(muted ? '\n' : s) }
function ask(q, hidden = false) {
  return new Promise((resolve) => {
    rl.question(q, (a) => { muted = false; resolve(a.trim()) })
    muted = hidden
  })
}

async function main() {
  const cloud = new XiaomiCloud()
  const username = await ask('Xiaomi account (email / phone / ID): ')
  const password = await ask('Password (hidden): ', true)
  let step = () => cloud.login(username, password)
  for (let i = 0; i < 6; i++) {
    try {
      await step()
      break
    } catch (e) {
      if (!(e instanceof LoginError)) throw e
      if (e.captcha) {
        const file = new URL('./data/captcha.jpg', import.meta.url)
        writeFileSync(file, e.captcha)
        console.log(`Captcha saved to ${file.pathname}`)
        const code = await ask('Captcha text: ')
        step = () => cloud.loginWithCaptcha(code)
      } else {
        const where = e.verifyPhone || e.verifyEmail || 'your phone/email'
        const code = await ask(`Verification code sent to ${where}: `)
        step = () => cloud.loginWithVerify(code)
      }
    }
  }
  const { userId, passToken } = cloud.userToken()
  if (!userId) throw new Error('login did not yield userId')
  console.log('Login OK. Fetching devices (region cn)...')
  const devices = await cloud.getDevices('cn')
  const cams = devices.filter((d) => /\.(camera|cateye|feeder)\./.test(d.model))
  for (const d of cams) console.log(`region=cn did=${d.did} model=${d.model} name=${JSON.stringify(d.name)} online=${d.isOnline}`)
  console.log(`devices=${devices.length} cameras=${cams.length}`)

  const cookies = String(cloud.cookies ?? cloud['cookies'] ?? '')
  const cUserId = cookies.split(';').map((s) => s.trim()).find((s) => s.startsWith('cUserId='))?.slice(8) ?? ''
  const serviceToken = String(cloud.serviceToken ?? cloud['serviceToken'] ?? '')
  const secBuf = cloud.ssecurity ?? cloud['ssecurity']
  const ssecurity = Buffer.isBuffer(secBuf) ? secBuf.toString('base64') : String(secBuf ?? '')
  if (!cUserId || !serviceToken || !ssecurity) {
    console.log(`Session fields missing: cUserId_len=${cUserId.length} serviceToken_len=${serviceToken.length} ssecurity_len=${ssecurity.length}`)
    console.log('Login may have succeeded but session export is incomplete; use the device line above for HAR/HAR fallback.')
  } else {
    const session = { userId, cUserId, passToken, serviceToken, ssecurity, cookies, sid: 'xiaomiio', updatedAt: new Date().toISOString() }
    const sessionPath = new URL('./data/session.json', import.meta.url)
    writeFileSync(sessionPath, JSON.stringify(session, null, 2) + '\n', { mode: 0o600 })
    console.log(`session written: ${sessionPath.pathname} (cUserId_len=${cUserId.length}, serviceToken_len=${serviceToken.length}, ssecurity_len=${ssecurity.length})`)
  }
  console.log('Send only the device line(s) above, not any token.')
}
main().catch((e) => { console.error('Login failed:', e?.message ?? e); process.exitCode = 1 }).finally(() => rl.close())
