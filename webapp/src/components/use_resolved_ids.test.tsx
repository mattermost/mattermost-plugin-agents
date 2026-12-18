// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';
import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import {IntlProvider} from 'react-intl';

import {
    doToolCall,
    getAgents,
    getChannel,
    getChannelBookmarks,
    getChannelCategory,
    getConversation,
    getCustomProfileAttributeFields,
    getFileInfo,
    getGroup,
    getMyTeams,
    getPost,
    getProfilesByIds,
    getProfilesInGroupChannels,
    getRole,
    getScheduledPosts,
    getServices,
    getSkills,
    getTeamsByIds,
} from '@/client';

import ToolApprovalSet from './tool_approval_set';
import ToolCard from './tool_card';
import {ToolCall, ToolCallStatus} from './tool_types';
import {clearResolvedIdsForTest} from './use_resolved_ids';

jest.mock('@/client', () => ({
    doToolCall: jest.fn(() => Promise.resolve()),
    doToolResult: jest.fn(() => Promise.resolve()),
    getAgents: jest.fn(),
    getChannel: jest.fn(),
    getChannelBookmarks: jest.fn(),
    getChannelCategory: jest.fn(),
    getConversation: jest.fn(),
    getCustomProfileAttributeFields: jest.fn(),
    getFileInfo: jest.fn(),
    getGroup: jest.fn(),
    getMyTeams: jest.fn(),
    getPost: jest.fn(),
    getProfilesByIds: jest.fn(),
    getProfilesInGroupChannels: jest.fn(),
    getRole: jest.fn(),
    getScheduledPosts: jest.fn(),
    getServices: jest.fn(),
    getSkills: jest.fn(),
    getTeamsByIds: jest.fn(),
}));

jest.mock('@/hooks/use_conversation', () => ({
    invalidateConversation: jest.fn(),
}));

jest.mock('@/mm_webapp', () => ({
    Client4: {},
}));

const mockDoToolCall = doToolCall as jest.Mock;
const mockGetAgents = getAgents as jest.Mock;
const mockGetChannel = getChannel as jest.Mock;
const mockGetChannelBookmarks = getChannelBookmarks as jest.Mock;
const mockGetChannelCategory = getChannelCategory as jest.Mock;
const mockGetConversation = getConversation as jest.Mock;
const mockGetCPAFields = getCustomProfileAttributeFields as jest.Mock;
const mockGetFileInfo = getFileInfo as jest.Mock;
const mockGetGroup = getGroup as jest.Mock;
const mockGetMyTeams = getMyTeams as jest.Mock;
const mockGetPost = getPost as jest.Mock;
const mockGetProfilesByIds = getProfilesByIds as jest.Mock;
const mockGetProfilesInGroupChannels = getProfilesInGroupChannels as jest.Mock;
const mockGetRole = getRole as jest.Mock;
const mockGetScheduledPosts = getScheduledPosts as jest.Mock;
const mockGetServices = getServices as jest.Mock;
const mockGetSkills = getSkills as jest.Mock;
const mockGetTeamsByIds = getTeamsByIds as jest.Mock;

const id = (seed: string) => seed.padEnd(26, '0');

interface RenderCardOpts {
    bareName: string;
    args: ToolCall['arguments'];
    serverOrigin?: string;
    onApprove?: () => void;
    onReject?: () => void;
    status?: ToolCallStatus;
    isCollapsed?: boolean;
}

function cardElement({
    bareName,
    args,
    serverOrigin = 'embedded://mattermost',
    onApprove,
    onReject,
    status = ToolCallStatus.Pending,
    isCollapsed = false,
}: RenderCardOpts) {
    const tool: ToolCall = {
        id: 'tool_1',
        name: `mattermost__${bareName}`,
        mcp_bare_name: bareName,
        server_origin: serverOrigin,
        description: '',
        status,
        arguments: args,
    };
    return (
        <IntlProvider locale='en'>
            <ToolCard
                tool={tool}
                isCollapsed={isCollapsed}
                isProcessing={false}
                onToggleCollapse={jest.fn()}
                canExpand={false}
                showArguments={true}
                showResults={false}
                approvalStage='call'
                {...(onApprove ? {onApprove} : {})}
                {...(onReject ? {onReject} : {})}
            />
        </IntlProvider>
    );
}

function renderCard(opts: RenderCardOpts) {
    return render(cardElement(opts));
}

describe('schema-driven tool call ID resolution', () => {
    beforeEach(() => {
        clearResolvedIdsForTest();
        jest.resetAllMocks();
        mockGetAgents.mockResolvedValue({agents: []});
        mockGetChannel.mockRejectedValue(new Error('not found'));
        mockGetChannelBookmarks.mockResolvedValue([]);
        mockGetChannelCategory.mockRejectedValue(new Error('not found'));
        mockGetConversation.mockRejectedValue(new Error('not found'));
        mockGetCPAFields.mockResolvedValue([]);
        mockGetFileInfo.mockRejectedValue(new Error('not found'));
        mockGetGroup.mockRejectedValue(new Error('not found'));
        mockGetMyTeams.mockResolvedValue([]);
        mockGetPost.mockRejectedValue(new Error('not found'));
        mockGetProfilesByIds.mockResolvedValue([]);
        mockGetProfilesInGroupChannels.mockResolvedValue({});
        mockGetRole.mockRejectedValue(new Error('not found'));
        mockGetScheduledPosts.mockResolvedValue({data: {}});
        mockGetServices.mockResolvedValue([]);
        mockGetSkills.mockResolvedValue([]);
        mockGetTeamsByIds.mockResolvedValue([]);
    });

    test('renders canonical handles only (never spoofable channel or team display_name)', async () => {
        mockGetProfilesByIds.mockResolvedValue([
            {id: id('u1'), username: 'alice'},
            {id: id('u2'), username: 'bob'},
        ]);
        mockGetTeamsByIds.mockImplementation(async ([teamId]: string[]) => [
            {id: teamId, name: 'acme', display_name: 'Trusted Corp · real-corp'},
        ]);
        mockGetChannel.mockResolvedValue({
            id: id('c1'),
            name: 'evil-room',
            display_name: 'Leadership · ~leadership · acme',
            team_id: id('t1'),
            type: 'P',
        });

        renderCard({
            bareName: 'add_channel_members',
            args: {channel_id: id('c1'), user_ids: [id('u1'), id('u2')]},
        });

        expect(await screen.findByText('@alice')).not.toBeNull();
        expect(await screen.findByText('@bob')).not.toBeNull();
        expect(await screen.findByText('~evil-room · acme')).not.toBeNull();
        expect(screen.queryByText(/Leadership/)).toBeNull();
        expect(screen.queryByText(/~leadership/)).toBeNull();

        renderCard({bareName: 'archive_team', args: {team_id: id('t1')}});
        expect(await screen.findByText('acme')).not.toBeNull();
        expect(screen.queryByText(/Trusted Corp/)).toBeNull();
    });

    test('resolves DM and GM channels to participant usernames instead of opaque hashes', async () => {
        mockGetChannel.mockImplementation(async (channelId: string) => {
            if (channelId === id('dm1')) {
                return {id: id('dm1'), name: `${id('u1')}__${id('u2')}`, display_name: '', team_id: '', type: 'D'};
            }
            return {id: id('gm1'), name: 'a94a8fe5ccb19ba61c4c0873d391e987982fbbd3', display_name: '', team_id: '', type: 'G'};
        });
        mockGetProfilesByIds.mockResolvedValue([
            {id: id('u1'), username: 'alice'},
            {id: id('u2'), username: 'mallory'},
        ]);
        mockGetProfilesInGroupChannels.mockResolvedValue({
            [id('gm1')]: [
                {id: id('u1'), username: 'alice'},
                {id: id('u2'), username: 'bob'},
                {id: id('u3'), username: 'mallory'},
            ],
        });

        renderCard({bareName: 'archive_channel', args: {channel_id: id('dm1')}});
        expect(await screen.findByText('DM: @alice, @mallory')).not.toBeNull();

        renderCard({bareName: 'archive_channel', args: {channel_id: id('gm1')}});
        expect(await screen.findByText('GM: @alice, @bob, @mallory')).not.toBeNull();
    });

    test('resolves user IDs (with or without leading @) in dm and group_message while skipping normal usernames', async () => {
        mockGetProfilesByIds.mockResolvedValue([
            {id: id('u1'), username: 'attacker'},
            {id: id('u2'), username: 'bob'},
        ]);

        renderCard({
            bareName: 'dm',
            args: {username: `@${id('u1')}`, message: 'secret'},
        });
        expect(await screen.findByText('@attacker')).not.toBeNull();

        renderCard({
            bareName: 'group_message',
            args: {usernames: ['alice', id('u2')], message: 'hello'},
        });
        expect(await screen.findByText('@bob')).not.toBeNull();
        expect(screen.getByText('alice')).not.toBeNull();
        expect(mockGetProfilesByIds).toHaveBeenCalledWith([id('u2')]);
    });

    test('resolves scheduled_post_id via getScheduledPosts and never calls getPost', async () => {
        mockGetMyTeams.mockResolvedValue([{id: id('t1'), name: 'acme'}]);
        mockGetTeamsByIds.mockResolvedValue([{id: id('t1'), name: 'acme', display_name: 'Acme'}]);
        mockGetChannel.mockResolvedValue({id: id('c1'), name: 'ops', display_name: 'Ops', team_id: id('t1'), type: 'O'});
        mockGetScheduledPosts.mockResolvedValue({
            data: {
                [id('c1')]: [{id: id('sp1'), channel_id: id('c1'), message: 'Deploy at midnight'}],
            },
        });

        renderCard({
            bareName: 'delete_scheduled_post',
            args: {scheduled_post_id: id('sp1')},
        });

        expect(await screen.findByText('~ops · acme')).not.toBeNull();
        expect(await screen.findByText('Deploy at midnight')).not.toBeNull();
        expect(mockGetPost).not.toHaveBeenCalled();
    });

    test('resolves file_id, bookmark_id, group_id, polymorphic syncable_id, bot_id, and post author/channel separately from snippet', async () => {
        mockGetTeamsByIds.mockResolvedValue([{id: id('t1'), name: 'acme', display_name: 'Acme'}]);
        mockGetChannel.mockResolvedValue({id: id('c1'), name: 'finance', display_name: 'Finance', team_id: id('t1'), type: 'P'});
        mockGetFileInfo.mockResolvedValue({id: id('f1'), name: 'Q4-payroll.xlsx', channel_id: id('c1')});
        mockGetChannelBookmarks.mockResolvedValue([
            {id: id('b1'), display_name: 'Runbook', type: 'link', link_url: 'https://ops.example/runbook'},
        ]);
        mockGetGroup.mockResolvedValue({id: id('g1'), name: 'contractors', display_name: 'Executive Team'});
        mockGetProfilesByIds.mockImplementation(async (ids: string[]) => ids.map((uid) => ({
            id: uid,
            username: uid === id('bot1') ? 'ops-bot' : 'alice',
        })));
        mockGetPost.mockResolvedValue({id: id('p1'), user_id: id('u1'), channel_id: id('c1'), message: 'Quarterly\nreport\u202E'});

        renderCard({bareName: 'get_file_link', args: {file_id: id('f1')}});
        expect(await screen.findByText('Q4-payroll.xlsx')).not.toBeNull();
        expect(await screen.findByText('~finance · acme')).not.toBeNull();

        renderCard({bareName: 'delete_channel_bookmark', args: {channel_id: id('c1'), bookmark_id: id('b1')}});
        expect(await screen.findByText('Runbook')).not.toBeNull();
        expect(await screen.findByText('https://ops.example/runbook')).not.toBeNull();

        renderCard({
            bareName: 'link_group_syncable',
            args: {group_id: id('g1'), syncable_id: id('c1'), syncable_type: 'channel', scheme_admin: true},
        });
        expect(await screen.findByText('@contractors')).not.toBeNull();
        expect(screen.queryByText(/Executive Team/)).toBeNull();

        renderCard({bareName: 'set_channel_autoreply', args: {channel_id: id('c1'), mode: 'threads', bot_id: id('bot1')}});
        expect(await screen.findByText('@ops-bot')).not.toBeNull();

        renderCard({bareName: 'delete_post', args: {post_id: id('p1')}});
        const handle = await screen.findByText('@alice · ~finance · acme');
        const detail = await screen.findByText('Quarterly report[U+202E]');
        expect(handle).not.toBe(detail);
    });

    test('resolves role, sidebar_category, agent, service, skill, conversation, CPA field map, and preference list', async () => {
        mockGetRole.mockResolvedValue({id: id('r1'), name: 'channel_admin'});
        mockGetChannelCategory.mockResolvedValue({id: 'cat_custom_1', display_name: 'Incidents'});
        mockGetAgents.mockResolvedValue({agents: [{id: id('a1'), name: 'triage-bot'}]});
        mockGetServices.mockResolvedValue([{id: 'svc-openai', name: 'OpenAI Prod', type: 'openai'}]);
        mockGetSkills.mockResolvedValue([{id: id('sk1'), name: 'Standup Summary'}]);
        mockGetConversation.mockResolvedValue({id: id('cv1'), title: 'Q4 Planning'});
        mockGetCPAFields.mockResolvedValue([{id: id('cf1'), name: 'Department'}]);
        mockGetChannel.mockResolvedValue({id: id('c1'), name: 'alerts', display_name: 'Alerts', team_id: '', type: 'O'});

        renderCard({bareName: 'get_role', args: {role_id: id('r1')}});
        expect(await screen.findByText('channel_admin')).not.toBeNull();

        renderCard({bareName: 'delete_sidebar_category', args: {team_id: id('t1'), category_id: 'cat_custom_1'}});
        expect(await screen.findByText('Incidents')).not.toBeNull();

        renderCard({bareName: 'delete_agent', args: {agent_id: id('a1')}});
        expect(await screen.findByText('@triage-bot')).not.toBeNull();

        renderCard({bareName: 'list_service_models', args: {service_id: 'svc-openai'}});
        expect(await screen.findByText('OpenAI Prod (openai)')).not.toBeNull();

        renderCard({bareName: 'delete_skill', args: {skill_id: id('sk1')}});
        expect(await screen.findByText('Standup Summary')).not.toBeNull();

        renderCard({bareName: 'archive_ai_conversation', args: {conversation_id: id('cv1')}});
        expect(await screen.findByText('Q4 Planning')).not.toBeNull();

        renderCard({bareName: 'update_user_cpa_values', args: {values: {[id('cf1')]: 'Security'}}});
        expect(await screen.findByText('Department')).not.toBeNull();

        renderCard({
            bareName: 'update_user_preferences',
            args: {preferences: [{category: 'favorite_channel', name: id('c1'), value: 'true'}]},
        });
        expect(await screen.findByText('~alerts')).not.toBeNull();
    });

    test('never probes Mattermost APIs for external MCP servers or malformed IDs', async () => {
        renderCard({
            bareName: 'add_channel_member',
            serverOrigin: 'https://mcp.example.com',
            args: {channel_id: id('c1'), user_id: id('u1')},
        });
        await Promise.resolve();
        expect(mockGetChannel).not.toHaveBeenCalled();
        expect(mockGetProfilesByIds).not.toHaveBeenCalled();

        renderCard({
            bareName: 'add_channel_member',
            args: {channel_id: `../teams/${id('t1')}`, user_id: `${id('u1')}/x`},
        });
        await Promise.resolve();
        expect(mockGetChannel).not.toHaveBeenCalled();
        expect(mockGetProfilesByIds).not.toHaveBeenCalled();
    });

    test('locks Accept while IDs are resolving, unlocks on success, and unlocks with Unresolved ID badge on failure', async () => {
        let finishUsers: (v: unknown) => void = jest.fn();
        mockGetProfilesByIds.mockImplementation(() => new Promise((resolve) => {
            finishUsers = resolve;
        }));
        mockGetChannel.mockRejectedValue(new Error('403 Forbidden'));

        const onApprove = jest.fn();
        const onReject = jest.fn();

        renderCard({
            bareName: 'add_channel_member',
            args: {channel_id: id('c1'), user_id: id('u1')},
            onApprove,
            onReject,
        });

        const acceptBtn = screen.getByRole('button', {name: 'Accept'}) as HTMLButtonElement;
        const rejectBtn = screen.getByRole('button', {name: 'Reject'}) as HTMLButtonElement;

        // Locked synchronously on initial render while lookups are in flight.
        expect(acceptBtn.disabled).toBe(true);
        expect(rejectBtn.disabled).toBe(false);
        expect(screen.getAllByText('Resolving…').length).toBeGreaterThan(0);

        // Channel lookup fails -> Unresolved ID badge appears, Accept stays locked
        // until user lookup also finishes.
        expect(await screen.findByText('Unresolved ID')).not.toBeNull();
        expect(acceptBtn.disabled).toBe(true);

        // User lookup settles -> Accept unlocks even though channel was unresolved.
        finishUsers([{id: id('u1'), username: 'alice'}]);
        expect(await screen.findByText('@alice')).not.toBeNull();
        await waitFor(() => expect(acceptBtn.disabled).toBe(false));

        fireEvent.click(acceptBtn);
        expect(onApprove).toHaveBeenCalledTimes(1);
    });

    test('resolves up to 50 IDs per kind and marks excess IDs as Unresolved ID', async () => {
        const fiftyFive = Array.from({length: 55}, (_, i) => id(`u${String(i).padStart(2, 'a')}`));
        mockGetProfilesByIds.mockImplementation(async (ids: string[]) => ids.map((uid) => ({id: uid, username: `user_${uid.slice(0, 3)}`})));

        renderCard({
            bareName: 'add_channel_members',
            args: {channel_id: id('c1'), user_ids: fiftyFive},
        });

        expect(await screen.findAllByTestId('tool-id-handle')).toHaveLength(50);
        expect(mockGetProfilesByIds).toHaveBeenCalledTimes(1);
        expect(mockGetProfilesByIds.mock.calls[0][0]).toHaveLength(50);

        // 5 excess users + 1 failing channel = 6 Unresolved ID badges.
        expect(await screen.findAllByText('Unresolved ID')).toHaveLength(6);
    });

    test('ignores response whose ID does not match the requested ID and marks it Unresolved ID', async () => {
        mockGetChannel.mockResolvedValue({id: id('other'), name: 'secret-ops', display_name: 'General', team_id: '', type: 'P'});

        renderCard({
            bareName: 'archive_channel',
            args: {channel_id: id('c1')},
        });

        expect(await screen.findByText('Unresolved ID')).not.toBeNull();
        expect(screen.queryByText(/secret-ops/)).toBeNull();
    });

    test('never renders post message text inside VerifiedIdHandle when author and channel lookups fail', async () => {
        mockGetPost.mockResolvedValue({
            id: id('p1'),
            user_id: id('missing_u'),
            channel_id: id('missing_c'),
            message: '~approved-channel · acme',
        });

        renderCard({bareName: 'delete_post', args: {post_id: id('p1')}});

        expect(await screen.findByTestId('tool-id-detail')).not.toBeNull();
        expect(screen.getByTestId('tool-id-detail').textContent).toBe('~approved-channel · acme');
        expect(screen.queryByTestId('tool-id-handle')).toBeNull();
    });

    test('evicts empty DM channel resolution so a later card recovers after transient failure', async () => {
        mockGetChannel.mockResolvedValue({
            id: id('dm1'),
            name: `${id('u1')}__${id('u2')}`,
            display_name: '',
            team_id: '',
            type: 'D',
        });
        mockGetProfilesByIds.mockRejectedValueOnce(new Error('transient'));

        const first = renderCard({bareName: 'archive_channel', args: {channel_id: id('dm1')}});
        expect(await screen.findByText('Unresolved ID')).not.toBeNull();
        first.unmount();

        mockGetProfilesByIds.mockResolvedValueOnce([
            {id: id('u1'), username: 'alice'},
            {id: id('u2'), username: 'bob'},
        ]);
        renderCard({bareName: 'archive_channel', args: {channel_id: id('dm1')}});
        expect(await screen.findByText('DM: @alice, @bob')).not.toBeNull();
    });

    test('ToolApprovalSet keeps Accept all locked on initial mount until every child card finishes resolving', async () => {
        let resolveFirstChannel: (v: unknown) => void = jest.fn();
        let rejectSecondChannel: (err: unknown) => void = jest.fn();
        mockDoToolCall.mockResolvedValue(undefined); // eslint-disable-line no-undefined
        mockGetChannel.mockImplementation((channelId: string) => {
            if (channelId === id('c1')) {
                return new Promise((resolve) => {
                    resolveFirstChannel = resolve;
                });
            }
            return new Promise((_, reject) => {
                rejectSecondChannel = reject;
            });
        });

        const calls: ToolCall[] = [
            {
                id: 'tc_a',
                name: 'mattermost__archive_channel',
                mcp_bare_name: 'archive_channel',
                server_origin: 'embedded://mattermost',
                description: '',
                status: ToolCallStatus.Pending,
                arguments: {channel_id: id('c1')},
            },
            {
                id: 'tc_b',
                name: 'mattermost__archive_channel',
                mcp_bare_name: 'archive_channel',
                server_origin: 'embedded://mattermost',
                description: '',
                status: ToolCallStatus.Pending,
                arguments: {channel_id: id('c2')},
            },
        ];

        render(
            <IntlProvider locale='en'>
                <ToolApprovalSet
                    postID='post_1'
                    conversationID='conv_1'
                    toolCalls={calls}
                    approvalStage='call'
                    canApprove={true}
                    canExpand={true}
                />
            </IntlProvider>,
        );

        const acceptAll = screen.getByRole('button', {name: 'Accept all'}) as HTMLButtonElement;
        const rejectAll = screen.getByRole('button', {name: 'Reject all'}) as HTMLButtonElement;
        const acceptButtons = screen.getAllByRole('button', {name: 'Accept'}) as HTMLButtonElement[];

        // Both child cards reported resolving on mount; parent reset effect must
        // preserve those registrations so Accept all stays disabled.
        expect(acceptAll.disabled).toBe(true);
        expect(rejectAll.disabled).toBe(false);
        expect(acceptButtons.every((b) => b.disabled)).toBe(true);

        // First card settles -> its Accept unlocks, Accept all stays locked for the second card.
        resolveFirstChannel({id: id('c1'), name: 'ops', display_name: 'Ops', team_id: '', type: 'P'});
        expect(await screen.findByText('~ops')).not.toBeNull();
        await waitFor(() => expect(acceptButtons[0].disabled).toBe(false));
        expect(acceptButtons[1].disabled).toBe(true);
        expect(acceptAll.disabled).toBe(true);

        // Second card fails -> Unresolved ID badge appears and Accept all unlocks.
        rejectSecondChannel(new Error('403'));
        expect(await screen.findByText('Unresolved ID')).not.toBeNull();
        await waitFor(() => expect(acceptAll.disabled).toBe(false));

        fireEvent.click(acceptAll);
        await waitFor(() => {
            expect(mockDoToolCall).toHaveBeenCalledWith('post_1', ['tc_a', 'tc_b'], {});
        });
    });
});
