import { expect } from '@playwright/test';
import { containerTest } from 'helpers/container-fixture';

import RunContainer from 'helpers/plugincontainer';
import MattermostContainer from 'helpers/mmcontainer';
import { MattermostPage } from 'helpers/mm';
import { AIPlugin } from 'helpers/ai-plugin';
import { OpenAIMockContainer, RunOpenAIMocks, responseTest } from 'helpers/openai-mock';

const username = 'regularuser';
const password = 'regularuser';

const test = containerTest(async (own) => {
    const mattermost = own(await RunContainer());
    const openAIMock = own(await RunOpenAIMocks(mattermost.network));
    return { mattermost, openAIMock };
});

let mattermost: MattermostContainer;
let openAIMock: OpenAIMockContainer;

test.beforeAll(async ({ containers }) => {
    ({ mattermost, openAIMock } = containers);
});

async function setupTestPage(page) {
    const mmPage = new MattermostPage(page);
    const aiPlugin = new AIPlugin(page);
    const url = mattermost.url();

    await mmPage.login(url, username, password);

    return { mmPage, aiPlugin };
}

/**
 * Helper: create a skill via the plugin REST API.
 * Returns the created skill object (with `id`, etc.).
 */
async function createSkillViaAPI(
    client: any,
    data: { name: string; description: string; template: string; is_shared: boolean },
) {
    const baseUrl = mattermost.url();
    const response = await fetch(`${baseUrl}/plugins/mattermost-ai/skills`, {
        method: 'POST',
        headers: {
            Authorization: `Bearer ${client.getToken()}`,
            'Content-Type': 'application/json',
        },
        body: JSON.stringify(data),
    });
    if (!response.ok) {
        throw new Error(`createSkillViaAPI failed: ${response.status} ${response.statusText}`);
    }
    return response.json();
}

/**
 * Helper: delete a skill via the plugin REST API.
 */
async function deleteSkillViaAPI(client: any, skillId: string) {
    const baseUrl = mattermost.url();
    const response = await fetch(`${baseUrl}/plugins/mattermost-ai/skills/${skillId}`, {
        method: 'DELETE',
        headers: {
            Authorization: `Bearer ${client.getToken()}`,
        },
    });
    if (!response.ok) {
        throw new Error(`deleteSkillViaAPI failed: ${response.status} ${response.statusText}`);
    }
}

/**
 * Helper: pin or unpin a skill via the plugin REST API.
 */
async function setPinViaAPI(client: any, skillId: string, pinned: boolean) {
    const baseUrl = mattermost.url();
    const response = await fetch(`${baseUrl}/plugins/mattermost-ai/skills/pins`, {
        method: 'PUT',
        headers: {
            Authorization: `Bearer ${client.getToken()}`,
            'Content-Type': 'application/json',
        },
        body: JSON.stringify({ skill_id: skillId, pinned }),
    });
    if (!response.ok) {
        throw new Error(`setPinViaAPI failed: ${response.status} ${response.statusText}`);
    }
}

/**
 * Helper: list all skills via the plugin REST API.
 */
async function listSkillsViaAPI(client: any) {
    const baseUrl = mattermost.url();
    const response = await fetch(`${baseUrl}/plugins/mattermost-ai/skills`, {
        method: 'GET',
        headers: {
            Authorization: `Bearer ${client.getToken()}`,
        },
    });
    if (!response.ok) {
        throw new Error(`listSkillsViaAPI failed: ${response.status} ${response.statusText}`);
    }
    return response.json();
}

/**
 * Helper: get pinned skill IDs via the plugin REST API.
 */
async function getPinsViaAPI(client: any): Promise<string[]> {
    const baseUrl = mattermost.url();
    const response = await fetch(`${baseUrl}/plugins/mattermost-ai/skills/pins`, {
        method: 'GET',
        headers: {
            Authorization: `Bearer ${client.getToken()}`,
        },
    });
    if (!response.ok) {
        throw new Error(`getPinsViaAPI failed: ${response.status} ${response.statusText}`);
    }
    return response.json();
}

/**
 * Helper: render a skill via the plugin REST API.
 */
async function renderSkillViaAPI(
    client: any,
    skillId: string,
    channelId = '',
    botId = '',
) {
    const baseUrl = mattermost.url();
    const response = await fetch(`${baseUrl}/plugins/mattermost-ai/skills/${skillId}/render`, {
        method: 'POST',
        headers: {
            Authorization: `Bearer ${client.getToken()}`,
            'Content-Type': 'application/json',
        },
        body: JSON.stringify({ channel_id: channelId, bot_id: botId }),
    });
    if (!response.ok) {
        throw new Error(`renderSkillViaAPI failed: ${response.status} ${response.statusText}`);
    }
    return response.json();
}

/**
 * Helper: open the Skills management modal directly. The real
 * formatting-bar menu path is covered by the submenu tests below.
 */
async function openSkillsModal(page) {
    await page.evaluate(() => {
        const store = (window as any).store || (window as any).__store;
        if (!store?.dispatch) {
            throw new Error('Mattermost Redux store is unavailable');
        }
        store.dispatch({ type: 'SHOW_SKILLS_MODAL', show: true });
    });
    await expect(page.getByRole('dialog', {name: 'Skills'})).toBeVisible({ timeout: 10000 });
}

// ---------------------------------------------------------------------------
// 1. Skills Management Modal
// ---------------------------------------------------------------------------
test.describe('Skills Management Modal', () => {
    let createdSkillIds: string[] = [];
    let userClient: any;

    test.beforeAll(async () => {
        userClient = await mattermost.getClient(username, password);
    });

    test.afterAll(async () => {
        for (const id of createdSkillIds) {
            try {
                await deleteSkillViaAPI(userClient, id);
            } catch {
                // best-effort cleanup
            }
        }
    });

    test('modal displays title, tabs, search, and create button', async ({ page }) => {
        await setupTestPage(page);
        await openSkillsModal(page);

        // Verify modal structure
        await expect(page.getByRole('dialog', {name: 'Skills'})).toBeVisible();
        await expect(page.getByText('All Skills')).toBeVisible();
        await expect(page.getByText('Your Skills')).toBeVisible();
        await expect(page.getByPlaceholder('Search skills')).toBeVisible();
        await expect(page.getByRole('button', { name: 'Create new' })).toBeVisible();
    });

    test('can create a new skill through the modal form', async ({ page }) => {
        await setupTestPage(page);
        await openSkillsModal(page);

        // Click "Create new" to show the form
        await page.getByRole('button', { name: 'Create new' }).click();
        await expect(page.getByText('New Skill')).toBeVisible();

        // Fill the form (default visibility is Private, which is fine for this test)
        await page.getByPlaceholder('Enter a title for your skill').fill('Modal Test Skill');
        await page.getByPlaceholder('Enter a brief description').fill('Created via modal');
        await page.getByPlaceholder('Enter the skill instructions').fill('Hello from modal test');

        // Save (use exact match to avoid matching "Saved messages" button in header)
        await page.getByRole('button', { name: 'Save', exact: true }).click();

        // The form should collapse and the skill should appear in the list
        await expect(page.getByText('Modal Test Skill')).toBeVisible({ timeout: 10000 });

        // Record the created skill for cleanup
        const skills = await listSkillsViaAPI(userClient);
        const created = skills.find((s: any) => s.name === 'Modal Test Skill');
        if (created) {
            createdSkillIds.push(created.id);
        }
    });

    test('can edit an existing skill and verify persistence', async ({ page }) => {
        // Seed a skill via API
        const skill = await createSkillViaAPI(userClient, {
            name: 'Editable Skill',
            description: 'Before edit',
            template: 'Before template',
            is_shared: true,
        });
        createdSkillIds.push(skill.id);

        await setupTestPage(page);
        await openSkillsModal(page);

        // Open the skill in the edit view (same shell as New Skill)
        await page.getByText('Editable Skill').click();

        // The form should show pre-filled values
        const titleInput = page.getByPlaceholder('Enter a title for your skill');
        await expect(titleInput).toHaveValue('Editable Skill');

        // Edit the title
        await titleInput.fill('Edited Skill Title');
        await page.getByRole('button', { name: 'Save', exact: true }).click();

        // The updated name should appear in the list
        await expect(page.getByText('Edited Skill Title')).toBeVisible({ timeout: 10000 });
        await expect(page.getByText('Editable Skill')).not.toBeVisible();

        // Verify persistence: close and reopen the modal
        // Dispatch close action to dismiss the modal
        await page.evaluate(() => {
            const store = (window as any).store || (window as any).__store;
            if (store?.dispatch) {
                store.dispatch({type: 'SHOW_SKILLS_MODAL', show: false});
            }
        });
        await expect(page.getByRole('dialog', {name: 'Skills'})).toBeHidden({ timeout: 10000 });

        // Reopen
        await openSkillsModal(page);
        await expect(page.getByText('Edited Skill Title')).toBeVisible({ timeout: 10000 });
    });

    test('can search for skills by name', async ({ page }) => {
        // Seed two skills with distinct names
        const skillA = await createSkillViaAPI(userClient, {
            name: 'Alpha Search Skill',
            description: 'First',
            template: 'template alpha',
            is_shared: true,
        });
        createdSkillIds.push(skillA.id);

        const skillB = await createSkillViaAPI(userClient, {
            name: 'Beta Search Skill',
            description: 'Second',
            template: 'template beta',
            is_shared: true,
        });
        createdSkillIds.push(skillB.id);

        await setupTestPage(page);
        await openSkillsModal(page);

        // Both should initially be visible
        await expect(page.getByText('Alpha Search Skill')).toBeVisible();
        await expect(page.getByText('Beta Search Skill')).toBeVisible();

        // Search for Alpha only
        await page.getByPlaceholder('Search skills').fill('Alpha');
        await expect(page.getByText('Alpha Search Skill')).toBeVisible();
        await expect(page.getByText('Beta Search Skill')).not.toBeVisible();

        // Clear search to restore both
        await page.getByPlaceholder('Search skills').fill('');
        await expect(page.getByText('Beta Search Skill')).toBeVisible();
    });

    test('can switch between All Skills and Your Skills tabs', async ({ page }) => {
        // Seed a skill by regularuser
        const mySkill = await createSkillViaAPI(userClient, {
            name: 'My Own Skill',
            description: 'Created by regularuser',
            template: 'my template',
            is_shared: true,
        });
        createdSkillIds.push(mySkill.id);

        // Seed a skill by admin (a different user)
        const adminClient = await mattermost.getAdminClient();
        const adminSkill = await createSkillViaAPI(adminClient, {
            name: 'Admin Created Skill',
            description: 'Created by admin',
            template: 'admin template',
            is_shared: true,
        });

        await setupTestPage(page);
        await openSkillsModal(page);

        // All Skills tab: both should be visible
        await expect(page.getByText('My Own Skill')).toBeVisible();
        await expect(page.getByText('Admin Created Skill')).toBeVisible();

        // Switch to Your Skills tab
        await page.getByText('Your Skills').click();

        // Only the current user's skill should appear
        await expect(page.getByText('My Own Skill')).toBeVisible();
        await expect(page.getByText('Admin Created Skill')).not.toBeVisible();

        // Switch back to All Skills
        await page.getByText('All Skills').click();
        await expect(page.getByText('Admin Created Skill')).toBeVisible();

        // Clean up admin skill
        try {
            await deleteSkillViaAPI(adminClient, adminSkill.id);
        } catch {
            // best-effort
        }
    });

    test('can pin and unpin a skill via the API and verify state in modal', async ({ page }) => {
        const skill = await createSkillViaAPI(userClient, {
            name: 'Pinnable Skill',
            description: 'For pin test',
            template: 'pin template',
            is_shared: true,
        });
        createdSkillIds.push(skill.id);

        // Pin via API
        await setPinViaAPI(userClient, skill.id, true);

        // Verify pinned via API
        const pins = await getPinsViaAPI(userClient);
        expect(pins).toContain(skill.id);

        // Open modal and verify the skill is visible (pinned state reflected)
        await setupTestPage(page);
        await openSkillsModal(page);
        await expect(page.getByText('Pinnable Skill')).toBeVisible();

        // Unpin via API
        await setPinViaAPI(userClient, skill.id, false);

        // Verify unpinned via API
        const pinsAfter = await getPinsViaAPI(userClient);
        expect(pinsAfter).not.toContain(skill.id);
    });

    test('empty state shows "No skills found" message', async ({ page }) => {
        await setupTestPage(page);
        await openSkillsModal(page);

        // Search for something that doesn't exist
        await page.getByPlaceholder('Search skills').fill('xyznonexistent99999');
        await expect(page.getByText('No skills found')).toBeVisible({ timeout: 5000 });
    });
});

// ---------------------------------------------------------------------------
// 2. Skills in AI Actions Submenu (formatting bar)
// ---------------------------------------------------------------------------
test.describe('Skills in AI Actions Submenu', () => {
    let userClient: any;
    let createdSkillIds: string[] = [];

    test.beforeAll(async () => {
        userClient = await mattermost.getClient(username, password);
    });

    test.afterAll(async () => {
        for (const id of createdSkillIds) {
            try {
                await deleteSkillViaAPI(userClient, id);
            } catch {
                // best-effort cleanup
            }
        }
    });

    test('skills appear in the AI actions submenu and insert text on click', async ({ page }) => {
        const skill = await createSkillViaAPI(userClient, {
            name: 'Formatting Bar Skill',
            description: 'Appears in AI actions',
            template: 'Inserted via formatting bar',
            is_shared: true,
        });
        createdSkillIds.push(skill.id);

        await setupTestPage(page);

        const postTextbox = page.getByTestId('post_textbox');
        await postTextbox.click();

        // The AI actions button is only present when the server includes the
        // pluggable AI actions menu (custom mattermost build). Skip on stock images.
        const aiButton = page.locator('#aiActionsMenu');
        if (!await aiButton.isVisible({ timeout: 5000 }).catch(() => false)) {
            test.skip(true, 'AI Actions menu not available (requires custom server build)');
            return;
        }

        await aiButton.click();
        await page.getByText('Skills', {exact: true}).hover();

        await expect(page.getByText('Formatting Bar Skill')).toBeVisible({ timeout: 10000 });
        await page.getByText('Formatting Bar Skill').click();

        await expect(postTextbox).toHaveValue(/Inserted via formatting bar/, { timeout: 10000 });
    });

    test('"Manage skills" in the submenu opens the management modal', async ({ page }) => {
        await setupTestPage(page);

        const postTextbox = page.getByTestId('post_textbox');
        await postTextbox.click();

        const aiButton = page.locator('#aiActionsMenu');
        if (!await aiButton.isVisible({ timeout: 5000 }).catch(() => false)) {
            test.skip(true, 'AI Actions menu not available (requires custom server build)');
            return;
        }

        await aiButton.click();
        await page.getByText('Skills', {exact: true}).hover();
        await page.getByText('Manage skills').click();

        await expect(page.getByRole('dialog', {name: 'Skills'})).toBeVisible({ timeout: 10000 });
        await expect(page.getByText('All Skills')).toBeVisible();
    });
});

// ---------------------------------------------------------------------------
// 3. Pinned skills are offered as buttons in the RHS empty state
// ---------------------------------------------------------------------------
test.describe('Pinned skills in the RHS empty state', () => {
    let userClient: any;
    let createdSkillIds: string[] = [];

    test.beforeAll(async () => {
        userClient = await mattermost.getClient(username, password);
    });

    test.afterAll(async () => {
        for (const id of createdSkillIds) {
            try {
                await setPinViaAPI(userClient, id, false);
            } catch {
                // best-effort
            }
            try {
                await deleteSkillViaAPI(userClient, id);
            } catch {
                // best-effort
            }
        }
    });

    test('a pinned skill is a button in the RHS new chat and runs when clicked; an unpinned one is not offered', async ({ page }) => {
        const pinned = await createSkillViaAPI(userClient, {
            name: 'RHS Pinned Skill',
            description: 'Pinned, so the new chat offers it',
            template: 'Pinned skill template content',
            is_shared: true,
        });
        createdSkillIds.push(pinned.id);
        await setPinViaAPI(userClient, pinned.id, true);

        const unpinned = await createSkillViaAPI(userClient, {
            name: 'RHS Unpinned Skill',
            description: 'Not pinned, so the new chat does not offer it',
            template: 'Unpinned template content',
            is_shared: true,
        });
        createdSkillIds.push(unpinned.id);

        const { aiPlugin } = await setupTestPage(page);
        await aiPlugin.openRHS();
        await expect(aiPlugin.rhsPostTextarea).toBeVisible({ timeout: 30000 });

        const rhs = aiPlugin.getRhsContainer();
        const pinnedSkill = rhs.getByRole('button', { name: 'RHS Pinned Skill' });
        await expect(pinnedSkill).toBeVisible({ timeout: 30000 });
        await expect(rhs.getByRole('button', { name: 'RHS Unpinned Skill' })).toHaveCount(0);

        // Clicking it posts the rendered skill as the chat's first message.
        await openAIMock.addCompletionMock(responseTest);
        await pinnedSkill.click();
        await expect(rhs.getByTestId('post-message-text').getByText('Pinned skill template content')).toBeVisible({ timeout: 30000 });
    });
});

// ---------------------------------------------------------------------------
// 4. Skill Visibility (Public / Private)
// ---------------------------------------------------------------------------
test.describe('Skill Visibility', () => {
    let regularClient: any;
    let secondClient: any;
    let createdSkillIds: string[] = [];

    test.beforeAll(async () => {
        regularClient = await mattermost.getClient(username, password);
        secondClient = await mattermost.getClient('seconduser', 'seconduser');
    });

    test.afterAll(async () => {
        for (const id of createdSkillIds) {
            try {
                await deleteSkillViaAPI(regularClient, id);
            } catch {
                // best-effort
            }
        }
    });

    test('private skill is only visible to its creator', async () => {
        const skill = await createSkillViaAPI(regularClient, {
            name: 'Private Vis Test',
            description: 'Only for me',
            template: 'secret',
            is_shared: false,
        });
        createdSkillIds.push(skill.id);

        // Creator should see it via API
        const regularSkills = await listSkillsViaAPI(regularClient);
        expect(regularSkills.find((s: any) => s.id === skill.id)).toBeTruthy();

        // Second user should NOT see it via API
        const secondSkills = await listSkillsViaAPI(secondClient);
        expect(secondSkills.find((s: any) => s.id === skill.id)).toBeUndefined();
    });

    test('public skill is visible to other users', async () => {
        const skill = await createSkillViaAPI(regularClient, {
            name: 'Public Vis Test',
            description: 'For everyone',
            template: 'public template',
            is_shared: true,
        });
        createdSkillIds.push(skill.id);

        // Creator should see it
        const regularSkills = await listSkillsViaAPI(regularClient);
        expect(regularSkills.find((s: any) => s.id === skill.id)).toBeTruthy();

        // Second user should also see it
        const secondSkills = await listSkillsViaAPI(secondClient);
        expect(secondSkills.find((s: any) => s.id === skill.id)).toBeTruthy();
    });

    test('another user cannot delete someone else\'s skill', async () => {
        const skill = await createSkillViaAPI(regularClient, {
            name: 'Auth Test Skill',
            description: 'Owned by regularuser',
            template: 'auth template',
            is_shared: true,
        });
        createdSkillIds.push(skill.id);

        // Second user tries to delete it -- should fail
        const baseUrl = mattermost.url();
        const response = await fetch(`${baseUrl}/plugins/mattermost-ai/skills/${skill.id}`, {
            method: 'DELETE',
            headers: { Authorization: `Bearer ${secondClient.getToken()}` },
        });
        expect(response.ok).toBe(false);

        // Verify skill still exists
        const skills = await listSkillsViaAPI(regularClient);
        expect(skills.find((s: any) => s.id === skill.id)).toBeTruthy();
    });
});

// ---------------------------------------------------------------------------
// 5. Context Variables (template rendering)
// ---------------------------------------------------------------------------
test.describe('Context Variables', () => {
    let userClient: any;
    let createdSkillIds: string[] = [];

    test.beforeAll(async () => {
        userClient = await mattermost.getClient(username, password);
    });

    test.afterAll(async () => {
        for (const id of createdSkillIds) {
            try {
                await setPinViaAPI(userClient, id, false).catch(() => {});
                await deleteSkillViaAPI(userClient, id);
            } catch {
                // best-effort
            }
        }
    });

    test('a skill with a context variable is rendered when picked from the RHS composer\'s AI actions', async ({ page }) => {
        const skill = await createSkillViaAPI(userClient, {
            name: 'Context Pill',
            description: 'Renders username',
            template: 'Greetings {{.Username}}!',
            is_shared: false,
        });
        createdSkillIds.push(skill.id);

        // Left unpinned: a pinned skill is also a button in the new chat, and the skill
        // name must match only the AI actions menu item here.
        const { aiPlugin } = await setupTestPage(page);
        await aiPlugin.openRHS();
        await expect(aiPlugin.rhsPostTextarea).toBeEnabled({ timeout: 30000 });

        // Skills are registered as the host composer's AI action (registerAIActionMenuItemComponent). The
        // AI actions button is only present when the server includes the pluggable AI actions menu.
        const aiButton = aiPlugin.getRhsContainer().locator('#aiActionsMenu');
        if (!await aiButton.isVisible({ timeout: 5000 }).catch(() => false)) {
            test.skip(true, 'AI Actions menu not available (requires custom server build)');
            return;
        }
        await aiButton.click();
        await page.getByText('Skills', {exact: true}).hover();
        await page.getByText('Context Pill').click();

        // The template is rendered with the real username, not shown as a template variable.
        await expect(aiPlugin.rhsPostTextarea).toHaveValue('Greetings regularuser!', { timeout: 30000 });

        // Mock the bot response, then send it.
        await openAIMock.addCompletionMock(responseTest);
        await aiPlugin.rhsSendButton.click();
        await expect(aiPlugin.getRhsContainer().getByTestId('post-message-text').getByText('Greetings regularuser!')).toBeVisible({ timeout: 30000 });
    });
});
