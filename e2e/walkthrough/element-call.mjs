// A real call between Mattermost and Matrix, run by TestElementCall (E2E_UI=1).
// Carol opens the call from the card in Mattermost, Alice joins from Element,
// and both must receive the other's sound and picture through the media server.
// Results go to results.json in UI_OUT_DIR, with a screenshot of every page.
//
// Input: CALL_SCENARIO (JSON).

import {mkdirSync, writeFileSync} from 'node:fs';
import {join} from 'node:path';

import {chromium, expect} from '@playwright/test';

import {ElementAppPage, populateLocalStorageWithCredentials} from './element.mjs';

const scenario = JSON.parse(process.env.CALL_SCENARIO || '{}');
const outDir = process.env.UI_OUT_DIR || '.';
mkdirSync(outDir, {recursive: true});
const TIMEOUT = 30_000;

process.env.PW_BASE_URL = scenario.mattermostURL;
process.env.PW_ADMIN_USERNAME = 'admin';
process.env.PW_ADMIN_PASSWORD = 'unused';
process.env.PW_ADMIN_EMAIL = 'admin@example.com';
process.env.PW_HEADLESS = 'true';
const {TestBrowser} = await import('@mattermost/playwright-lib');

const browser = await chromium.launch({
    // A test pattern and a beep stand in for the camera and the microphone.
    args: ['--use-fake-ui-for-media-stream', '--use-fake-device-for-media-stream'],
    ...(process.env.E2E_CHROMIUM ? {executablePath: process.env.E2E_CHROMIUM} : {}),
});

/** Remembers the connections of every page, to read what they receive. */
async function prepare(context) {
    await context.addInitScript(() => {
        window.testConnections = [];
        const Original = window.RTCPeerConnection;
        window.RTCPeerConnection = class extends Original {
            constructor(...args) {
                super(...args);
                window.testConnections.push(this);
            }
        };
    });
}

/** Bytes of sound and frames of picture the frame has received so far. */
async function received(frame) {
    return frame.locator('body').evaluate(async () => {
        const total = {audioBytes: 0, videoFrames: 0};
        for (const connection of window.testConnections) {
            for (const report of (await connection.getStats()).values()) {
                if (report.type === 'inbound-rtp' && report.kind === 'audio') {
                    total.audioBytes += report.bytesReceived;
                }
                if (report.type === 'inbound-rtp' && report.kind === 'video') {
                    total.videoFrames += report.framesDecoded || 0;
                }
            }
        }
        return total;
    });
}

async function expectMedia(frame) {
    await expect.poll(async () => (await received(frame)).videoFrames, {timeout: TIMEOUT}).toBeGreaterThan(10);
    const before = await received(frame);
    await expect.poll(async () => {
        const now = await received(frame);
        return now.videoFrames > before.videoFrames && now.audioBytes > before.audioBytes;
    }, {timeout: TIMEOUT}).toBe(true);
}

const pages = {};
const results = [];
const problems = [];

/** Remembers what goes wrong in a page, to explain a failed step. */
function watch(who, page) {
    const note = (text) => problems.push(`${who}: ${text}`.slice(0, 500));
    page.on('pageerror', (err) => note(`page error: ${err.message}`));
    page.on('console', (message) => message.type() === 'error' && note(`console: ${message.text()}`));
    page.on('requestfailed', (request) => note(`no answer: ${request.url().split('?')[0]} ${request.failure()?.errorText}`));
    page.on('response', (response) => response.status() >= 400 && note(`${response.status()}: ${response.url().split('?')[0]}`));
    page.on('crash', () => note('the page crashed'));
    return page;
}

/** Prints what every page shows. A log is easier to get at than a screenshot. */
async function explain() {
    for (const [who, page] of Object.entries(pages)) {
        const text = await page.locator('body').innerText({timeout: 5000}).catch((err) => `(${err.message})`);
        console.log(`${who} is at ${page.url().split('?')[0]} and shows:\n${text.slice(0, 3000)}`);
    }
    console.log(`Problems in the pages:\n${problems.slice(-40).join('\n') || 'none'}`);
}

/** Runs a step; later steps build on it, so the first failure ends the run. */
async function step(name, fn) {
    try {
        await fn();
        results.push({name, ok: true});
        console.log(`ok   ${name}`);
    } catch (err) {
        results.push({name, ok: false, message: err.message});
        console.log(`FAIL ${name}: ${err.message}`);
        await explain();
        throw err;
    } finally {
        for (const [who, page] of Object.entries(pages)) {
            await page.screenshot({path: join(outDir, `call-${results.length}-${who}.png`)}).catch(() => {});
        }
    }
}

let failed = false;
try {
    const {context: loginContext} = await new TestBrowser(browser).login({username: scenario.carol.username, password: scenario.carol.password});
    const storageState = await loginContext.storageState();
    // The login helper does not say when Mattermost refuses it.
    expect(storageState.cookies.map((cookie) => cookie.name), 'Carol is signed in to Mattermost').toContain('MMAUTHTOKEN');
    await loginContext.close();
    const carol = await browser.newContext({storageState, viewport: {width: 1280, height: 800}});
    await prepare(carol);
    pages.mattermost = watch('mattermost', await carol.newPage());
    const card = pages.mattermost.getByTestId('matrix-call-card').last();

    await step('the card opens Element Call with the name of whoever clicks it', async () => {
        await pages.mattermost.goto(`${scenario.mattermostURL}/${scenario.teamName}/channels/${scenario.channelName}`);
        const link = card.getByRole('link', {name: 'Join the call'});
        await link.waitFor({timeout: TIMEOUT});
        for (const label of [/skip for now/i, /^skip$/i, /not now/i]) {
            await pages.mattermost.getByRole('button', {name: label}).first().click({timeout: 500}).catch(() => {});
        }
        const opened = carol.waitForEvent('page');
        await link.click();
        pages.carol = watch('carol', await opened);
        await pages.carol.getByTestId('lobby_joinCall').click({timeout: TIMEOUT});
        await expect(pages.carol.getByTestId('incall_leave')).toBeVisible({timeout: TIMEOUT});
        await expect(pages.carol.getByTestId('name_tag').first()).toContainText(scenario.carol.displayName, {timeout: TIMEOUT});
    });

    let aliceCall;
    await step('a Matrix user joins the same call with the Join button in Element', async () => {
        const context = await browser.newContext({viewport: {width: 1280, height: 800}});
        await prepare(context);
        pages.alice = watch('alice', await context.newPage());
        await populateLocalStorageWithCredentials(pages.alice, {
            homeserverBaseUrl: scenario.homeserverURL,
            userId: scenario.alice.userID,
            accessToken: scenario.alice.token,
            deviceId: scenario.alice.deviceID,
        });
        const element = new ElementAppPage(pages.alice, scenario.elementURL);
        await element.open();
        await element.viewRoomById(scenario.roomID);
        await pages.alice.locator('.mx_RoomHeader button', {hasText: /^\s*Join\s*$/}).first().click({timeout: TIMEOUT});
        aliceCall = pages.alice.frameLocator('iframe[src*="/widgets/element-call/"]');
        const lobby = aliceCall.getByTestId('lobby_joinCall');
        const leave = aliceCall.getByTestId('incall_leave');
        await expect(lobby.or(leave).first()).toBeVisible({timeout: TIMEOUT});
        if (await lobby.isVisible()) {
            await lobby.click();
        }
        await expect(leave).toBeVisible({timeout: TIMEOUT});
    });

    await step('both receive the sound and the picture of the other', async () => {
        await Promise.all([expectMedia(pages.carol), expectMedia(aliceCall)]);
    });

    await step('the card in Mattermost lists who is in the call', async () => {
        await expect(card).toContainText('Call in progress');
        await expect(card).toContainText(scenario.alice.name, {timeout: TIMEOUT});
        await expect(card).toContainText(scenario.carol.displayName, {timeout: TIMEOUT});
    });

    await step('the card shows that the call ended when everybody left', async () => {
        await aliceCall.getByTestId('incall_leave').click();
        // Carol just closes the window.
        await pages.carol.close();
        await expect(card).toContainText('Call ended', {timeout: TIMEOUT});
        await expect(card.getByRole('link')).toHaveCount(0);
    });
} catch (err) {
    failed = true;
    if (results.every((r) => r.ok)) {
        results.push({name: 'prepare', ok: false, message: String(err)});
        console.log(`FAIL prepare: ${err}`);
    }
} finally {
    writeFileSync(join(outDir, 'results.json'), JSON.stringify(results, null, 2));
    await browser.close();
}
process.exit(failed ? 1 : 0);
