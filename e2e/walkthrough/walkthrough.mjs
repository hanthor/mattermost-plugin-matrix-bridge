// Drives the Mattermost and Element web UIs against the stack deployed by
// TestWalkthrough and captures the screenshots used in docs/WALKTHROUGH.md:
// first the setup on both sides, then every bridged feature as it looks on
// both sides, with demo people (avatars and names) and demo content.
//
// Mattermost is driven with Mattermost's own Playwright library
// (@mattermost/playwright-lib: API login, ChannelsPage, SystemConsolePage).
// Element is driven with helpers mirrored from element-web's Playwright
// suite (./element.mjs). Actions that are not what a screenshot is about go
// through the REST APIs, so the pictures stay stable across UI releases.
//
// Input: WALKTHROUGH_SCENARIO (JSON) with URLs and credentials.
// Output: PNGs named after their step plus manifest.json in scenario.outDir;
// on failures, a screenshot and the page HTML per step in the debug directory.

import {mkdirSync, readdirSync, readFileSync, unlinkSync, writeFileSync} from 'node:fs';
import {dirname, join} from 'node:path';
import {fileURLToPath} from 'node:url';

import {ElementAppPage, populateLocalStorageWithCredentials} from './element.mjs';

const scenario = JSON.parse(process.env.WALKTHROUGH_SCENARIO || '{}');
if (!scenario.mattermostURL) {
    console.error('WALKTHROUGH_SCENARIO is required');
    process.exit(2);
}

// The Mattermost library reads its server settings from the environment.
process.env.PW_BASE_URL = scenario.mattermostURL;
process.env.PW_ADMIN_USERNAME = scenario.adminUsername;
process.env.PW_ADMIN_PASSWORD = scenario.adminPassword;
process.env.PW_ADMIN_EMAIL = scenario.adminEmail || 'admin@example.com';
process.env.PW_HEADLESS = 'true';
const {chromium, expect} = await import('@playwright/test');
const {TestBrowser, ChannelsPage, SystemConsolePage} = await import('@mattermost/playwright-lib');

mkdirSync(scenario.outDir, {recursive: true});
for (const old of readdirSync(scenario.outDir)) {
    if (old.endsWith('.png')) {
        unlinkSync(join(scenario.outDir, old));
    }
}
const debugDir = process.env.WALKTHROUGH_DEBUG_DIR || join(scenario.outDir, '..', 'walkthrough-debug');
mkdirSync(debugDir, {recursive: true});

const manifest = {generatedAtUTC: scenario.generatedAtUTC, steps: []};
const openPages = new Set();
const viewport = {width: 1440, height: 900};
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function shot(page, slug, caption) {
    const file = `${slug}.png`;
    await page.screenshot({path: join(scenario.outDir, file)});
    manifest.steps.push({file, caption});
    console.log(`📸 ${file} — ${caption}`);
}

async function step(name, fn) {
    try {
        await fn();
    } catch (err) {
        console.error(`step "${name}" failed: ${err.message}`);
        manifest.steps.push({error: name, message: err.message});
        const slug = name.replace(/[^a-z0-9]+/gi, '-');
        let i = 0;
        for (const page of openPages) {
            i += 1;
            try {
                await page.screenshot({path: join(debugDir, `${slug}-${i}.png`)});
                writeFileSync(join(debugDir, `${slug}-${i}.txt`), `${page.url()}\n\n${await page.content()}`);
            } catch {
                // the page may already be closed
            }
        }
    }
}

// ---------- REST helpers ----------

async function mmApi(method, path, body, token = scenario.adminToken) {
    const isForm = body instanceof FormData;
    const res = await fetch(`${scenario.mattermostURL}/api/v4${path}`, {
        method,
        headers: isForm ? {Authorization: `Bearer ${token}`} : {Authorization: `Bearer ${token}`, 'Content-Type': 'application/json'},
        body: isForm ? body : (body ? JSON.stringify(body) : undefined),
    });
    const text = await res.text();
    if (!res.ok) {
        throw new Error(`${method} ${path}: ${res.status} ${text}`);
    }
    return text ? JSON.parse(text) : {};
}

async function mmLogin(username, password) {
    const res = await fetch(`${scenario.mattermostURL}/api/v4/users/login`, {
        method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({login_id: username, password}),
    });
    if (!res.ok) {
        throw new Error(`login ${username}: ${res.status}`);
    }
    return res.headers.get('token');
}

async function matrixApi(method, path, body, token = scenario.alice.token, contentType = 'application/json') {
    const res = await fetch(`${scenario.homeserverURL}${path}`, {
        method,
        headers: {Authorization: `Bearer ${token}`, 'Content-Type': contentType},
        body: contentType === 'application/json' ? (body ? JSON.stringify(body) : undefined) : body,
    });
    const text = await res.text();
    if (!res.ok) {
        throw new Error(`${method} ${path}: ${res.status} ${text}`);
    }
    return text ? JSON.parse(text) : {};
}

let txn = Date.now();
async function matrixSend(roomID, type, content, token = scenario.alice.token) {
    txn += 1;
    return matrixApi('PUT', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/send/${type}/${txn}`, content, token);
}

async function matrixText(roomID, body, extra = {}, token = scenario.alice.token) {
    return matrixSend(roomID, 'm.room.message', {msgtype: 'm.text', body, ...extra}, token);
}

async function matrixUpload(data, filename, token = scenario.alice.token, contentType = 'image/png') {
    const res = await matrixApi('POST', `/_matrix/media/v3/upload?filename=${encodeURIComponent(filename)}`, data, token, contentType);
    return res.content_uri;
}

// ---------- README pictures: one message, seen on both sides ----------

/** The width a message may take in a README picture, as in a narrow window. */
const cropWidth = 460;

/** The Mattermost post with this text, or its attachment or card. */
const mmMessage = (session, text) => session.page.locator('[data-testid="channel_view"] .post', {hasText: text}).last();

/** The Element message with this text. */
const elementMessage = (session, text) => session.page.locator('.mx_RoomView_timeline .mx_EventTile', {hasText: text}).last();

/**
 * Cuts one message out of an app: from its avatar to the end of what it shows,
 * without the empty space beside it, hover toolbars, link previews or confetti.
 */
async function crop(session, message) {
    const page = session.page;
    await message.waitFor({timeout: 60_000});
    await page.mouse.move(0, 0);
    const style = await page.addStyleTag({content: `
        [data-testid="channel_view"] .post__content { max-width: ${cropWidth}px !important; }
        .mx_RoomView_timeline .mx_EventTile { max-width: ${cropWidth + 90}px !important; }
        canvas, .mx_TextualBody_urlPreviews, .mx_ReadReceiptGroup, .mx_EventTile_msgOption, .mx_MessageActionBar,
        .post-menu, .mx_ReactionsRow_addReactionButton { display: none !important; }`});
    try {
        await message.scrollIntoViewIfNeeded();
        await sleep(1000);
        const clip = await message.evaluate((el) => {
            let [left, top, right, bottom] = [Infinity, Infinity, -Infinity, -Infinity];
            const add = (r) => {
                if (r.width > 1 && r.height > 1) {
                    left = Math.min(left, r.left);
                    top = Math.min(top, r.top);
                    right = Math.max(right, r.right);
                    bottom = Math.max(bottom, r.bottom);
                }
            };
            const seen = (node) => node.checkVisibility({checkOpacity: true, checkVisibilityCSS: true});
            const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
            while (walker.nextNode()) {
                if (walker.currentNode.textContent.trim() && seen(walker.currentNode.parentElement)) {
                    const range = document.createRange();
                    range.selectNodeContents(walker.currentNode);
                    [...range.getClientRects()].forEach(add);
                }
            }
            [...el.querySelectorAll('img, button, .matrix-call-card, .Reaction')].filter(seen).forEach((n) => add(n.getBoundingClientRect()));
            return {x: left, y: top, width: right - left, height: bottom - top};
        });
        const margin = 8;
        return await page.screenshot({clip: {
            x: Math.max(0, clip.x - margin), y: Math.max(0, clip.y - margin),
            width: clip.width + (2 * margin), height: clip.height + (2 * margin),
        }});
    } finally {
        await style.evaluate((node) => node.remove());
    }
}

/** Puts a message as Mattermost and as Element show it side by side, with an arrow for the way it went. */
async function pair(slug, direction, mattermost, element, caption) {
    const arrows = {right: 'M4 20h84M70 6l20 14-20 14', left: 'M92 20H8M26 6L6 20l20 14', both: 'M8 20h80M24 6L6 20l18 14M72 6l18 14-18 14'};
    const side = (name, png) => `<div class="side"><h1>${name}</h1><div class="card"><img src="data:image/png;base64,${png.toString('base64')}"></div></div>`;
    const context = await browser.newContext({viewport: {width: 1160, height: 800}, deviceScaleFactor: 2});
    const page = await context.newPage();
    await page.setContent(`<!doctype html><style>
        body { margin: 0; font-family: Inter, "Open Sans", Helvetica, Arial, sans-serif; }
        #pair { display: flex; padding: 20px; background: #f3f5f8; }
        .side { width: 500px; display: flex; flex-direction: column; }
        h1 { margin: 0 0 8px 2px; font-size: 14px; font-weight: 600; color: #5b6472; }
        .card { box-sizing: border-box; flex: 1; display: flex; align-items: center; padding: 8px; background: #fff; border: 1px solid #d9dee6; border-radius: 10px; }
        img { zoom: .5; max-width: 964px; }
        svg { flex: 1; align-self: center; margin: 24px 12px 0; }
      </style><div id="pair">${side('Mattermost', mattermost)}
        <svg viewBox="0 0 96 40" fill="none" stroke="#1c58d9" stroke-width="5" stroke-linecap="round" stroke-linejoin="round"><path d="${arrows[direction]}"/></svg>
        ${side('Element', element)}</div>`);
    await page.waitForFunction(() => [...document.images].every((i) => i.complete && i.naturalWidth));
    await page.locator('#pair').screenshot({path: join(scenario.outDir, `${slug}.png`)});
    await context.close();
    manifest.steps.push({file: `${slug}.png`, caption});
    console.log(`📸 ${slug}.png — ${caption}`);
}

const localpart = (userID) => userID.slice(1).split(':')[0];
const here = dirname(fileURLToPath(import.meta.url));

/** Stock portrait for a demo person (see avatars/README.md for sources). */
const portrait = (key) => readFileSync(join(here, 'avatars', `${key}.jpg`));

// ---------- Demo people: portraits and names ----------

const browser = await chromium.launch(process.env.E2E_CHROMIUM ? {executablePath: process.env.E2E_CHROMIUM} : {});

/** Renders a demo "image attachment" to PNG. */
async function renderPNG({text, subtitle = '', color, width = 256, height = 256}) {
    const context = await browser.newContext({viewport: {width, height}, deviceScaleFactor: 1});
    const page = await context.newPage();
    const fontSize = subtitle ? Math.round(height / 5) : Math.round(height / 2.2);
    await page.setContent(`<!doctype html><html><body style="margin:0">
      <div style="width:${width}px;height:${height}px;background:${color};display:flex;flex-direction:column;align-items:center;justify-content:center;
                  font-family:Inter,Helvetica,Arial,sans-serif;color:#fff">
        <div style="font-size:${fontSize}px;font-weight:700;letter-spacing:1px">${text}</div>
        ${subtitle ? `<div style="font-size:${Math.round(height / 11)}px;opacity:.85;margin-top:8px">${subtitle}</div>` : ''}
      </div></body></html>`);
    const png = await page.locator('div').first().screenshot({type: 'png'});
    await context.close();
    return png;
}

const people = {
    ada: {username: scenario.adminUsername, first: 'Ada', last: 'Admin'},
    carol: {username: scenario.carol.username, first: 'Carol', last: 'Carter', id: scenario.carol.id},
    dave: {username: scenario.dave.username, first: 'Dave', last: 'Diaz', id: scenario.dave.id},
    alice: {userID: scenario.alice.userID, token: scenario.alice.token, name: 'Alice Anders'},
    bob: {userID: scenario.bob.userID, token: scenario.bob.token, name: 'Bob Brandt'},
};

async function setUpPeople() {
    // Show full names rather than usernames, as most teams configure it.
    await mmApi('PUT', '/config/patch', {TeamSettings: {TeammateNameDisplay: 'full_name'}});
    const adminUser = await mmApi('GET', `/users/username/${scenario.adminUsername}`);
    people.ada.id = adminUser.id;
    for (const key of ['ada', 'carol', 'dave']) {
        const p = people[key];
        await mmApi('PUT', `/users/${p.id}/patch`, {first_name: p.first, last_name: p.last, position: key === 'ada' ? 'Workspace admin' : 'Mattermost user'});
        const form = new FormData();
        form.append('image', new Blob([portrait(key)], {type: 'image/jpeg'}), `${key}.jpg`);
        await mmApi('POST', `/users/${p.id}/image`, form);
    }
    for (const key of ['alice', 'bob']) {
        const p = people[key];
        const mxc = await matrixUpload(portrait(key), `${key}.jpg`, p.token, 'image/jpeg');
        await matrixApi('PUT', `/_matrix/client/v3/profile/${encodeURIComponent(p.userID)}/displayname`, {displayname: p.name}, p.token);
        await matrixApi('PUT', `/_matrix/client/v3/profile/${encodeURIComponent(p.userID)}/avatar_url`, {avatar_url: mxc}, p.token);
    }
}

// ---------- Mattermost (via @mattermost/playwright-lib) ----------

/**
 * Logs a user in with the library's API login, then moves the signed-in
 * storage state into a context with the tutorial's viewport and 2x scale.
 */
async function mattermostSession(username, password) {
    const testBrowser = new TestBrowser(browser);
    const {context: loginContext} = await testBrowser.login({username, password});
    const storageState = await loginContext.storageState();
    await loginContext.close();

    const context = await browser.newContext({
        storageState, baseURL: scenario.mattermostURL, viewport, deviceScaleFactor: 2,
    });
    const page = await context.newPage();
    openPages.add(page);
    const channels = new ChannelsPage(page);
    return {
        context,
        page,
        channels,
        systemConsole: new SystemConsolePage(page),
        async openChannel(name) {
            await channels.goto(scenario.teamName, name);
            await channels.centerView.postCreate.toBeVisible();
            await dismissMattermostTips(page);
            await sleep(1000);
        },
        /** Posts text and waits for it to render; waitFor is plain text to look for once markdown is rendered. */
        async post(text, waitFor = text) {
            await channels.postMessage(text);
            await this.waitForText(waitFor);
        },
        async waitForText(text, timeout = 60_000) {
            // Not "last post": a bridged event can land right after it.
            await channels.centerView.container.getByText(text, {exact: false}).last().waitFor({timeout});
            await sleep(750);
        },
        /** Runs a slash command through the send button, which the autocomplete cannot swallow. */
        async slash(command) {
            const postCreate = channels.centerView.postCreate;
            await postCreate.writeMessage(command);
            await page.keyboard.press('Escape');
            await postCreate.sendMessage();
            await expect(postCreate.input).toHaveValue('', {timeout: 10_000});
            await sleep(2500);
        },
        async close() {
            openPages.delete(page);
            await context.close();
        },
    };
}

async function dismissMattermostTips(page) {
    // The unlicensed server shows a "Preview Mode" announcement bar.
    const banner = page.locator('.announcement-bar__close').first();
    if (await banner.isVisible().catch(() => false)) {
        await banner.click().catch(() => {});
    }
    for (const label of [/skip for now/i, /^skip$/i, /not now/i]) {
        const button = page.getByRole('button', {name: label}).first();
        if (await button.isVisible().catch(() => false)) {
            await button.click().catch(() => {});
        }
    }
}

/** Opens the bridge's side panel from the channel header. */
async function openBridgePanel(session) {
    // Mattermost shows a plugin's header action as an icon in the app bar on the right.
    const button = session.page.locator(`[id="app-bar-icon-${scenario.pluginID}"] [role="button"]`).first();
    await button.waitFor({timeout: 60_000});
    await button.click();
    await session.page.getByText('Your Matrix account', {exact: true}).first().waitFor({timeout: 60_000});
    await sleep(1500);
}

// ---------- Element ----------

async function elementSession(person) {
    const context = await browser.newContext({viewport, deviceScaleFactor: 2});
    const page = await context.newPage();
    openPages.add(page);
    await populateLocalStorageWithCredentials(page, {
        homeserverBaseUrl: scenario.homeserverURL,
        userId: person.userID,
        accessToken: person.token,
        deviceId: person.deviceID,
    });
    const app = new ElementAppPage(page, scenario.elementURL);
    await app.open();
    return {context, page, app, async close() {
        openPages.delete(page);
        await context.close();
    }};
}

// ---------- The tutorial ----------

const mirror = scenario.mode === 'mirror';
const channelName = 'bridge-demo';
let ada;
let carol;
let alice;
let channelID = '';
let roomID = '';
let helloPostID = '';
let helloEventID = '';

await step('people', async () => {
    await setUpPeople();
});

if (!mirror) {
// ===== Part 1: setup on the Mattermost side =====

await step('setup: mattermost login', async () => {
    ada = await mattermostSession(scenario.adminUsername, scenario.adminPassword);
});

await step('setup: plugin management', async () => {
    await ada.page.goto('/admin_console/plugins/plugin_management');
    await ada.systemConsole.sidebar.toBeVisible();
    const row = ada.page.getByText('Mattermost bridge for Matrix').first();
    await row.waitFor({timeout: 60_000});
    await row.scrollIntoViewIfNeeded();
    await dismissMattermostTips(ada.page);
    await sleep(1000);
    await shot(ada.page, 'setup-mm-plugin-management', 'System Console → Plugins → Plugin Management: upload the bridge bundle and enable it.');
});

await step('setup: plugin settings', async () => {
    await ada.page.goto(`/admin_console/plugins/plugin_${scenario.pluginID}`);
    await ada.systemConsole.sidebar.toBeVisible();
    await ada.page.getByText('Matrix Server URL', {exact: true}).first().waitFor({timeout: 60_000});
    await ada.page.getByRole('button', {name: 'Regenerate'}).first().waitFor({timeout: 30_000});
    await ada.page.waitForLoadState('networkidle');
    await dismissMattermostTips(ada.page);
    await sleep(1000);
    await shot(ada.page, 'setup-mm-plugin-settings', 'The bridge settings: homeserver URL and the two appservice tokens the plugin generated.');

    const download = ada.page.getByRole('button', {name: /download/i}).first();
    await download.scrollIntoViewIfNeeded();
    await sleep(500);
    await shot(ada.page, 'setup-mm-registration-download', 'Further down, the registration file for the homeserver is generated from these settings.');
});

await step('setup: test connection', async () => {
    await ada.openChannel('town-square');
    await ada.slash('/matrix test');
    await shot(ada.page, 'setup-mm-matrix-test', '`/matrix test` confirms the homeserver connection and the appservice permissions.');
});

await step('setup: bridge an existing channel', async () => {
    // Off-Topic existed before the plugin was enabled, so it has no room yet.
    // publish=true makes a public room, so Matrix users can join it directly.
    await ada.openChannel('off-topic');
    await ada.slash('/matrix create publish=true');
    await shot(ada.page, 'setup-mm-matrix-create', 'For a channel that existed before the bridge, `/matrix create publish=true` creates a public Matrix room and bridges it.');
});

await step('setup: new channel gets a room automatically', async () => {
    const team = await mmApi('GET', `/teams/name/${scenario.teamName}`);
    const channel = await mmApi('POST', '/channels', {
        team_id: team.id, name: channelName, display_name: 'Bridge Demo', type: 'O', purpose: 'Where Mattermost meets Matrix',
    });
    channelID = channel.id;

    // The plugin creates and maps a room for every new channel; wait for it.
    const deadline = Date.now() + 60_000;
    while (!roomID) {
        const list = await mmApi('POST', '/commands/execute', {channel_id: channelID, command: '/matrix list'});
        const match = /Bridge Demo → `(![^`]+)`/.exec(list.text || '');
        if (match) {
            roomID = match[1];
            break;
        }
        if (Date.now() > deadline) {
            throw new Error(`no room was created for the new channel: ${list.text}`);
        }
        await sleep(1000);
    }
    await mmApi('POST', `/channels/${channelID}/members`, {user_id: people.carol.id});
    await ada.openChannel(channelName);
    await ada.slash('/matrix status');
    await shot(ada.page, 'setup-mm-matrix-status', 'A channel created after the bridge was enabled gets a room automatically; `/matrix status` shows it.');
});

// ===== Part 1b: the Matrix side =====

await step('setup: element login', async () => {
    alice = await elementSession(scenario.alice);
});

await step('setup: element join room', async () => {
    await alice.page.goto(`${scenario.elementURL}/#/room/${roomID}`);
    await alice.page.locator('.mx_RoomPreviewBar').waitFor({timeout: 60_000});
    await sleep(1000);
    await shot(alice.page, 'setup-element-room-preview', 'In Element, a Matrix user opens the bridged room: the bridge bot created it, so it is a normal Matrix room.');
    await alice.app.viewRoomById(roomID);
    await alice.app.openMemberList();
    await shot(alice.page, 'setup-element-members', 'After joining, the member list shows the bridge bot and a ghost user for every channel member.');
    await alice.app.closeRightPanel();
    await ada.waitForText('joined the channel');
    await shot(ada.page, 'setup-mm-matrix-user-joined', 'Back in Mattermost, the Matrix user appears as a remote user who joined the channel.');
});

// ===== Part 2: features, both ways =====

await step('feature: formatted message to matrix', async () => {
    await ada.post(
        'Welcome to the **Bridge Demo**! Everything posted here is mirrored to Matrix: _formatting_, `code`, [links](https://matrix.org) and lists:\n- bridged in both directions\n- with your name and avatar',
        'Everything posted here is mirrored',
    );
    await shot(ada.page, 'feature-mm-message', 'Ada posts a formatted message in Mattermost.');
    const hello = await mmApi('GET', `/channels/${channelID}/posts?per_page=5`);
    helloPostID = hello.order.find((id) => hello.posts[id].message.includes('Bridge Demo'));
    await alice.app.viewRoomById(roomID);
    await alice.app.waitForMessage('Everything posted here is mirrored');
    await shot(alice.page, 'feature-element-message', 'The same message in Element, sent by Ada\'s ghost user with her name and avatar, formatting intact.');
    await pair('readme-message', 'right',
        await crop(ada, mmMessage(ada, 'Everything posted here is mirrored')),
        await crop(alice, elementMessage(alice, 'Everything posted here is mirrored')),
        'A formatted message from Mattermost, in Element.');
});

await step('feature: formatted message to mattermost', async () => {
    await alice.app.sendMessage('Hello from **Matrix**! Replies, edits, reactions and files all flow back the other way. 🎉');
    await ada.waitForText('Hello from');
    await shot(ada.page, 'feature-mm-message-from-matrix', 'Alice\'s reply arrives in Mattermost as a remote user with her Matrix display name and avatar.');
    await pair('readme-reply', 'left',
        await crop(ada, mmMessage(ada, 'flow back the other way')),
        await crop(alice, elementMessage(alice, 'flow back the other way')),
        'A message from Element, in Mattermost.');
});

await step('feature: threads', async () => {
    const carolToken = await mmLogin(scenario.carol.username, scenario.carol.password);
    await mmApi('POST', '/posts', {channel_id: channelID, root_id: helloPostID, message: 'Thread replies stay threaded on both sides.'}, carolToken);
    const messages = await matrixApi('GET', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/messages?dir=b&limit=30`);
    const target = (messages.chunk || []).find((ev) => ev.type === 'm.room.message' && (ev.content?.body || '').includes('Bridge Demo'));
    helloEventID = target.event_id;
    await matrixText(roomID, 'And a Matrix thread reply lands in the same Mattermost thread.', {
        'm.relates_to': {rel_type: 'm.thread', event_id: helloEventID, is_falling_back: true, 'm.in_reply_to': {event_id: helloEventID}},
    });
    await ada.waitForText('2 replies');
    const root = await ada.channels.centerView.getPostById(helloPostID);
    await root.openAThread();
    await ada.channels.sidebarRight.toBeVisible();
    await ada.page.locator('#rhsContainer').getByText('same Mattermost thread').waitFor({timeout: 60_000});
    await sleep(1000);
    await shot(ada.page, 'feature-mm-thread', 'A Mattermost thread with a reply from Carol and one from Alice on Matrix.');
    await ada.channels.sidebarRight.closeButton.click();
    await alice.app.viewRoomById(roomID);
    await alice.page.locator('.mx_ThreadSummary').first().waitFor({timeout: 60_000});
    await sleep(1000);
    await shot(alice.page, 'feature-element-thread', 'In Element the same conversation is a Matrix thread under Ada\'s message.');
});

await step('feature: edits', async () => {
    await mmApi('PUT', `/posts/${helloPostID}/patch`, {message: 'Welcome to the **Bridge Demo**! Everything posted here is mirrored to Matrix: _formatting_, `code`, [links](https://matrix.org) and lists:\n- bridged in both directions\n- with your name and avatar\n- **and edits**'});
    await alice.app.waitForMessage('and edits');
    await alice.page.getByText('(edited)').first().waitFor({timeout: 60_000});
    await shot(alice.page, 'feature-element-edit', 'Ada edits her post; Element shows the edited message with the "(edited)" marker.');
    const own = await matrixApi('GET', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/messages?dir=b&limit=30`);
    const mine = (own.chunk || []).find((ev) => ev.sender === scenario.alice.userID && (ev.content?.body || '').includes('Hello from'));
    const edited = 'Hello from Matrix! Replies, edits, reactions and files all flow back the other way, including edits. 🎉';
    const editedHTML = 'Hello from <strong>Matrix</strong>! Replies, edits, reactions and files all flow back the other way, including edits. 🎉';
    await matrixText(roomID, `* ${edited}`, {
        format: 'org.matrix.custom.html',
        formatted_body: `* ${editedHTML}`,
        'm.new_content': {msgtype: 'm.text', body: edited, format: 'org.matrix.custom.html', formatted_body: editedHTML},
        'm.relates_to': {rel_type: 'm.replace', event_id: mine.event_id},
    });
    await ada.waitForText('including edits');
    await shot(ada.page, 'feature-mm-edit', 'Alice edits her Matrix message; Mattermost updates the post and marks it "Edited".');
});

await step('feature: reactions', async () => {
    const carolToken = await mmLogin(scenario.carol.username, scenario.carol.password);
    await mmApi('POST', '/reactions', {user_id: people.carol.id, post_id: helloPostID, emoji_name: 'tada'}, carolToken);
    await matrixSend(roomID, 'm.reaction', {'m.relates_to': {rel_type: 'm.annotation', event_id: helloEventID, key: '👍'}});
    await ada.page.locator('.post-reaction, .Reaction').nth(1).waitFor({timeout: 60_000});
    await sleep(1000);
    await shot(ada.page, 'feature-mm-reactions', 'Reactions from both networks on one post: Carol\'s 🎉 from Mattermost and Alice\'s 👍 from Matrix.');
    await alice.page.locator('.mx_ReactionsRow').first().waitFor({timeout: 60_000});
    await sleep(1000);
    await shot(alice.page, 'feature-element-reactions', 'The same reactions in Element.');
    await pair('readme-reactions', 'both',
        await crop(ada, mmMessage(ada, 'Everything posted here is mirrored')),
        await crop(alice, elementMessage(alice, 'Everything posted here is mirrored')),
        'Edits, reactions and thread replies from both sides on one message.');
});

await step('feature: mentions', async () => {
    const carolGhost = `${scenario.ghostPrefix}${people.carol.id}:${scenario.serverName}`;
    await matrixText(roomID, 'Carol Carter: mentions turn into real mentions on the other side.', {
        format: 'org.matrix.custom.html',
        formatted_body: `<a href="https://matrix.to/#/${carolGhost}">Carol Carter</a>: mentions turn into real mentions on the other side.`,
        'm.mentions': {user_ids: [carolGhost]},
    });
    await ada.waitForText('real mentions');
    await shot(ada.page, 'feature-mm-mention', 'Alice mentions Carol\'s ghost in Element; Mattermost renders it as an @carol mention.');
    await ada.post(`@matrix:${localpart(scenario.alice.userID)} and the other way round, a Mattermost mention becomes a Matrix pill.`, 'other way round');
    await alice.app.waitForMessage('other way round');
    await shot(alice.page, 'feature-element-mention', 'Ada mentions Alice\'s remote account in Mattermost; Element shows a pill for Alice.');
});

await step('feature: attachments', async () => {
    const chart = await renderPNG({text: 'Q3 numbers', subtitle: 'bridged-attachment.png · sent from Mattermost', color: '#1c58d9', width: 640, height: 360});
    const form = new FormData();
    form.append('channel_id', channelID);
    form.append('files', new Blob([chart], {type: 'image/png'}), 'bridged-attachment.png');
    const upload = await mmApi('POST', '/files', form);
    await mmApi('POST', '/posts', {channel_id: channelID, message: 'Images and files are re-uploaded on the other side.', file_ids: upload.file_infos.map((f) => f.id)});
    await alice.app.waitForMessage('Images and files');
    await alice.page.locator('.mx_EventTile img[src*="media"]').last().waitFor({timeout: 60_000});
    await sleep(1500);
    await shot(alice.page, 'feature-element-attachment', 'An image attached in Mattermost arrives in Element as an m.image event.');

    const photo = await renderPNG({text: 'Hello Mattermost', subtitle: 'from-matrix.png · sent from Element', color: '#0dbd8b', width: 640, height: 360});
    const mxc = await matrixUpload(photo, 'from-matrix.png');
    await matrixSend(roomID, 'm.room.message', {msgtype: 'm.image', body: 'from-matrix.png', url: mxc, info: {mimetype: 'image/png', w: 640, h: 360, size: photo.length}});
    // Mattermost shows a lone image without its filename: wait for a second rendered image.
    await ada.page.waitForFunction(() => document.querySelectorAll('[data-testid="channel_view"] .single-image-view__toggle, [data-testid="channel_view"] .image-loaded').length >= 2, null, {timeout: 60_000});
    await sleep(2000);
    await shot(ada.page, 'feature-mm-attachment', 'An image sent from Element shows up as a file attachment in Mattermost.');
    await pair('readme-picture', 'left',
        await crop(ada, ada.page.locator('[data-testid="channel_view"] .post').last()),
        await crop(alice, alice.page.locator('.mx_RoomView_timeline .mx_EventTile').last()),
        'A picture sent from Element, in Mattermost.');
});

await step('feature: typing', async () => {
    await matrixApi('PUT', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/typing/${encodeURIComponent(scenario.alice.userID)}`, {typing: true, timeout: 30_000});
    await ada.page.getByText(/is typing/).first().waitFor({timeout: 30_000});
    await shot(ada.page, 'feature-mm-typing', 'Typing in Element shows a typing indicator in Mattermost (appservice ephemeral events).');
    await matrixApi('PUT', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/typing/${encodeURIComponent(scenario.alice.userID)}`, {typing: false});
});

await step('feature: room topic', async () => {
    // The bridge bot created the room, so it hands Alice moderator power first
    // (what a room admin would do in Element's room settings).
    const asBot = `?user_id=${encodeURIComponent(scenario.bridgeBotUser)}`;
    const levels = await matrixApi('GET', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/state/m.room.power_levels/${asBot}`, undefined, scenario.asToken);
    levels.users = {...(levels.users || {}), [scenario.alice.userID]: 50};
    await matrixApi('PUT', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/state/m.room.power_levels/${asBot}`, levels, scenario.asToken);
    await matrixApi('PUT', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/state/m.room.topic/`, {topic: 'Where Mattermost meets Matrix — topic set from Element'});
    await ada.page.getByText('topic set from Element').first().waitFor({timeout: 60_000});
    await sleep(1000);
    await shot(ada.page, 'feature-mm-topic', 'Alice changes the room topic in Matrix; the Mattermost channel header follows.');
    await alice.app.viewRoomById(roomID);
    await sleep(1000);
    await shot(alice.page, 'feature-element-topic', 'The room in Element with the new topic.');
});

await step('feature: membership', async () => {
    await mmApi('POST', `/channels/${channelID}/members`, {user_id: people.dave.id});
    await matrixApi('POST', `/_matrix/client/v3/join/${encodeURIComponent(roomID)}`, {}, scenario.bob.token);
    // The join notice shows Bob's display name, or his username on servers that show usernames.
    await ada.channels.centerView.container.getByText(new RegExp(`Bob Brandt|${localpart(scenario.bob.userID)}`)).last().waitFor({timeout: 60_000});
    await sleep(750);
    await shot(ada.page, 'feature-mm-membership', 'Dave is added to the channel and Bob joins from Matrix: both show up on both sides.');
    await alice.app.viewRoomById(roomID);
    await alice.app.waitForMessage('joined the room');
    await alice.app.openMemberList();
    await shot(alice.page, 'feature-element-membership', 'Element\'s member list: the bridge bot, Matrix users, and a ghost for each Mattermost member.');
    await alice.app.closeRightPanel();
});

await step('feature: identity link and double puppeting', async () => {
    carol = await mattermostSession(scenario.carol.username, scenario.carol.password);
    await carol.openChannel(channelName);
    await carol.slash('/matrix link');
    await shot(carol.page, 'feature-mm-matrix-link', '`/matrix link` gives Carol a one-time code for the bridge bot in Matrix.');

    const codeMatch = /!mattermost link ([A-Z0-9]{8})/.exec(await carol.page.locator('body').innerText());
    if (!codeMatch) {
        throw new Error('link code not found on page');
    }
    const dm = await matrixApi('POST', '/_matrix/client/v3/createRoom', {preset: 'private_chat', is_direct: true, invite: [scenario.bridgeBotUser]});
    await sleep(2000);
    await matrixText(dm.room_id, `!mattermost link ${codeMatch[1]}`);
    await sleep(2500);
    await matrixText(dm.room_id, `!mattermost login ${scenario.alice.token}`);
    await alice.app.viewRoomById(dm.room_id);
    await alice.app.waitForMessage('Double puppeting enabled');
    await shot(alice.page, 'feature-element-bot-dm', 'In Element, the bridge bot confirms the link and, after `!mattermost login`, double puppeting.');

    await carol.post('Now my Mattermost messages come from my own Matrix account instead of a ghost.', 'my own Matrix account');
    await alice.app.viewRoomById(roomID);
    await alice.app.waitForMessage('my own Matrix account');
    await shot(alice.page, 'feature-element-double-puppet', 'Carol\'s Mattermost message in Element, sent by her linked Matrix account rather than a ghost.');
});

await step('feature: calls', async () => {
    // Mattermost → Matrix: the post the Calls plugin makes when a call starts.
    const carolToken = await mmLogin(scenario.carol.username, scenario.carol.password);
    await mmApi('POST', '/posts', {
        channel_id: channelID, type: 'custom_calls', message: '',
        props: {start_at: Date.now(), end_at: 0, participants: [people.carol.id]},
    }, carolToken);
    await alice.app.viewRoomById(roomID);
    await alice.app.waitForMessage('started a call in Mattermost');
    await shot(alice.page, 'feature-element-call-notice', 'Carol starts a Mattermost call; Element shows who started it, with a link to join. Audio and video stay in Mattermost.');

    // Matrix → Mattermost: a call member event from Element Call becomes a card.
    const member = `_${scenario.alice.userID}_DEMODEVICE`;
    await matrixApi('PUT', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/state/m.rtc.member/${encodeURIComponent(member)}`, {
        application: {type: 'm.call'}, member: {claimed_user_id: scenario.alice.userID},
    });
    await ada.page.getByText('Call in progress').first().waitFor({timeout: 60_000});
    await sleep(1000);
    await shot(ada.page, 'feature-mm-call-card', 'A call started from Matrix shows in the channel as a card with a join button.');
    await matrixApi('PUT', `/_matrix/client/v3/rooms/${encodeURIComponent(roomID)}/state/m.rtc.member/${encodeURIComponent(member)}`, {});

    // One call both sides can join.
    await ada.slash('/matrix call Weekly sync');
    await shot(ada.page, 'feature-mm-call-start', '`/matrix call` starts a call both sides can join through Element Call.');
    await alice.app.viewRoomById(roomID);
    await alice.app.waitForMessage('started a call: Weekly sync');
    await shot(alice.page, 'feature-element-call-join', 'The same call in Element: an announcement with the join link, and a widget in the room.');
    await pair('readme-call', 'right',
        await crop(ada, mmMessage(ada, 'Weekly sync')),
        await crop(alice, elementMessage(alice, 'started a call: Weekly sync')),
        'A call started in Mattermost, announced in Element with a link to join.');
});

await step('feature: bridge panel', async () => {
    await ada.openChannel(channelName);
    await openBridgePanel(ada);
    await ada.page.getByText('Bridged to Matrix').first().waitFor({timeout: 60_000});
    await shot(ada.page, 'feature-mm-panel', 'The bridge panel, opened from the Matrix icon in the app bar: the room this channel is bridged to, who is in it, a button to start a call, and how you appear in Matrix.');
    await ada.page.getByRole('button', {name: 'Link an existing Matrix account'}).click();
    await ada.page.getByText('!mattermost link').first().waitFor({timeout: 30_000});
    await sleep(500);
    await shot(ada.page, 'feature-mm-panel-link', 'Linking an account from the panel shows the code to send to the bridge bot, the same as `/matrix link`.');
});

await step('feature: bridge a channel from the panel', async () => {
    // A channel that is not bridged yet: unmap a scratch channel (new ones get a room automatically).
    const team = await mmApi('GET', `/teams/name/${scenario.teamName}`);
    const scratch = await mmApi('POST', '/channels', {team_id: team.id, name: 'scratch-demo', display_name: 'Scratch', type: 'O', purpose: 'Not bridged yet'});
    // Wait for the automatic room before taking it away again.
    const waitUntil = Date.now() + 60_000;
    for (;;) {
        const list = await mmApi('POST', '/commands/execute', {channel_id: scratch.id, command: '/matrix list'});
        if (/Scratch → `![^`]+`/.test(list.text || '')) {
            break;
        }
        if (Date.now() > waitUntil) {
            throw new Error(`no room was created for the scratch channel: ${list.text}`);
        }
        await sleep(1000);
    }
    await mmApi('POST', '/commands/execute', {channel_id: scratch.id, command: '/matrix unmap'});
    await ada.openChannel('scratch-demo');
    await openBridgePanel(ada);
    await ada.page.getByRole('button', {name: 'Bridge this channel'}).waitFor({timeout: 60_000});
    await shot(ada.page, 'feature-mm-panel-unbridged', 'For a channel that is not bridged, the panel offers a button that creates its Matrix room.');
    await ada.page.getByRole('button', {name: 'Bridge this channel'}).click();
    await ada.page.getByText('Bridged to Matrix').first().waitFor({timeout: 90_000});
    await sleep(1000);
    await shot(ada.page, 'feature-mm-panel-bridged', 'A moment later the channel is bridged, with its room and members.');
});

await step('operations: status and list', async () => {
    await ada.openChannel(channelName);
    await ada.slash('/matrix status');
    await shot(ada.page, 'ops-mm-matrix-status', '`/matrix status` shows the bridge state of the current channel.');
    await ada.slash('/matrix list');
    await shot(ada.page, 'ops-mm-matrix-list', '`/matrix list` shows every bridged channel in the team.');
});

}

// ===== Mirror mode: the way to migrate from Mattermost to Matrix =====

if (mirror) {
    let carolElement;

    await step('mirror: login', async () => {
        ada = await mattermostSession(scenario.adminUsername, scenario.adminPassword);
        alice = await elementSession(scenario.alice);
    });

    await step('mirror: settings', async () => {
        await ada.page.goto(`/admin_console/plugins/plugin_${scenario.pluginID}`);
        await ada.systemConsole.sidebar.toBeVisible();
        const label = ada.page.getByText('Enable Mirror Mode (Experimental)', {exact: true}).first();
        await label.waitFor({timeout: 60_000});
        await label.scrollIntoViewIfNeeded();
        await dismissMattermostTips(ada.page);
        await sleep(1000);
        await shot(ada.page, 'mirror-mm-plugin-settings', 'Mirror mode is one setting, plus an optional Matrix admin token so people can claim their account.');
    });

    await step('mirror: people have real accounts', async () => {
        const team = await mmApi('GET', `/teams/name/${scenario.teamName}`);
        const channel = await mmApi('POST', '/channels', {
            team_id: team.id, name: channelName, display_name: 'Bridge Demo', type: 'O', purpose: 'Where Mattermost meets Matrix',
        });
        channelID = channel.id;
        const deadline = Date.now() + 60_000;
        while (!roomID) {
            const list = await mmApi('POST', '/commands/execute', {channel_id: channelID, command: '/matrix list'});
            const match = /Bridge Demo → `(![^`]+)`/.exec(list.text || '');
            if (match) {
                roomID = match[1];
                break;
            }
            if (Date.now() > deadline) {
                throw new Error(`no room was created for the new channel: ${list.text}`);
            }
            await sleep(1000);
        }
        await mmApi('POST', `/channels/${channelID}/members`, {user_id: people.carol.id});
        await mmApi('POST', `/channels/${channelID}/members`, {user_id: people.dave.id});
        await ada.openChannel(channelName);
        await ada.post('Hello from Mattermost! In mirror mode everyone here has a real Matrix account, not a ghost.', 'real Matrix account');

        await alice.page.goto(`${scenario.elementURL}/#/room/${roomID}`);
        await alice.app.viewRoomById(roomID);
        await alice.app.waitForMessage('real Matrix account');
        await shot(alice.page, 'mirror-element-message', 'In Element the message comes from @' + scenario.adminUsername + ' — a normal account with her name and portrait.');
        await alice.app.openMemberList();
        await sleep(1500);
        await shot(alice.page, 'mirror-element-members', 'The member list shows each Mattermost person as @username on the homeserver, not an @_mattermost_ ghost.');
        await alice.app.closeRightPanel();
    });

    await step('mirror: claim an account', async () => {
        carol = await mattermostSession(scenario.carol.username, scenario.carol.password);
        await carol.openChannel(channelName);
        await openBridgePanel(carol);
        await carol.page.getByRole('button', {name: 'Claim my Matrix account'}).waitFor({timeout: 60_000});
        await shot(carol.page, 'mirror-mm-panel', 'The bridge panel shows Carol her Matrix account and a button to claim it.');
        await carol.page.getByRole('button', {name: 'Claim my Matrix account'}).click();
        await carol.page.getByText('One-time password').first().waitFor({timeout: 60_000});
        await sleep(500);
        await shot(carol.page, 'mirror-mm-panel-claimed', 'Claiming from the panel hands over the account and shows the one-time password once.');
        await carol.slash('/matrix claim');
        await shot(carol.page, 'mirror-mm-claim', '`/matrix claim` hands Carol her Matrix account, with a one-time password to sign in.');

        const carolToken = await mmLogin(scenario.carol.username, scenario.carol.password);
        // Claiming again in another channel gives a password to sign in with without showing a second reply here.
        const team = await mmApi('GET', `/teams/name/${scenario.teamName}`);
        const townSquare = await mmApi('GET', `/teams/${team.id}/channels/name/town-square`);
        const again = await mmApi('POST', '/commands/execute', {channel_id: townSquare.id, command: '/matrix claim'}, carolToken);
        const password = /One-time password[^`]*`([^`]+)`/.exec(again.text || '');
        if (!password) {
            throw new Error(`no one-time password in: ${again.text}`);
        }
        const loginRes = await fetch(`${scenario.homeserverURL}/_matrix/client/v3/login`, {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({type: 'm.login.password', identifier: {type: 'm.id.user', user: scenario.carol.username}, password: password[1]}),
        });
        if (!loginRes.ok) {
            throw new Error(`matrix login as carol: ${loginRes.status} ${await loginRes.text()}`);
        }
        const login = await loginRes.json();
        carolElement = await elementSession({userID: login.user_id, token: login.access_token, deviceID: login.device_id});
        await carolElement.app.viewRoomById(roomID);
        await carolElement.app.sendMessage('Typed in Element by Carol, signed in to her own account.');
        await carol.waitForText('signed in to her own account');
        await shot(carolElement.page, 'mirror-element-own-client', 'Carol signs in to Element with her claimed account and writes in the room.');
        await shot(carol.page, 'mirror-mm-own-post', 'In Mattermost the message is her own post, not a remote lookalike. Nothing is duplicated.');
    });

    await step('mirror: status', async () => {
        await ada.openChannel(channelName);
        await ada.slash('/matrix status');
        await shot(ada.page, 'mirror-mm-matrix-status', '`/matrix status` reports mirror mode, how many accounts exist and how many are claimed.');
    });
}

await browser.close();
writeFileSync(join(scenario.outDir, 'manifest.json'), JSON.stringify(manifest, null, 2) + '\n');
console.log(`walkthrough complete: ${manifest.steps.filter((s) => s.file).length} screenshots, ${manifest.steps.filter((s) => s.error).length} failed steps`);
