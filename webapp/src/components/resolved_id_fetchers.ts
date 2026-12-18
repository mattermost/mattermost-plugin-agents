// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {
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
import {isValidId} from '@/utils/ids';

export type ResolvedEntityKind =
    | 'user'
    | 'channel'
    | 'team'
    | 'post'
    | 'file'
    | 'bookmark'
    | 'scheduled_post'
    | 'group'
    | 'role'
    | 'sidebar_category'
    | 'agent'
    | 'service'
    | 'skill'
    | 'conversation'
    | 'cpa_field';

export interface ResolvedIdHint {

    // Canonical, restricted identifier (e.g. "@alice", "~ops · acme",
    // "DM: @alice, @bob", "@security-team"). Rendered in its own verified node,
    // never populated with free-form message text or user-editable display names.
    handle?: string;

    // Optional secondary detail rendered in a separate DOM node from handle
    // (e.g. post snippet or channel context for a file/bookmark).
    detail?: string;
}

export type ResolvedIdEntry =
    | {status: 'loading'}
    | {status: 'resolved'; hint: ResolvedIdHint}
    | {status: 'unresolved'};

export interface ResolveRef {
    cacheKey: string;
    kind: ResolvedEntityKind;
    id: string;
    channelId?: string;
    teamId?: string;
}

const POST_SNIPPET_LENGTH = 80;
const CATEGORY_ID_PATTERN = /^[a-zA-Z0-9_-]{1,128}$/;

// Mirrors llm.SanitizeNonPrintableChars and folds all whitespace (including
// newlines) so user-supplied text can never fake a second line.
const unsafeChars = /[\p{C}\p{Z}\p{Variation_Selector}\p{Default_Ignorable_Code_Point}]/gu;

export function escapeUnsafe(text: string): string {
    return text.replace(unsafeChars, (ch) => {
        if ((/\s/).test(ch)) {
            return ' ';
        }
        return `[U+${ch.codePointAt(0)!.toString(16).toUpperCase().padStart(4, '0')}]`;
    }).replace(/ {2,}/g, ' ').trim();
}

function clip(text: string): string {
    const clean = escapeUnsafe(text);
    return clean.length > POST_SNIPPET_LENGTH ? `${clean.slice(0, POST_SNIPPET_LENGTH)}…` : clean;
}

export function isSafeCategoryId(value: unknown): value is string {
    return typeof value === 'string' && CATEGORY_ID_PATTERN.test(value);
}

// Session-level caches for successful lookups. Failed lookups are never cached
// permanently so transient errors can recover on later cards.
const resolvedHints = new Map<string, ResolvedIdHint>();
const inflight = new Map<string, Promise<void>>();
const teamNameLookups = new Map<string, Promise<string>>();
const channelHandleLookups = new Map<string, Promise<string>>();
const bookmarksByChannel = new Map<string, Promise<Array<{id: string; display_name: string; type: string; link_url?: string; file_id?: string}>>>();
const myTeamsLookup = {promise: null as Promise<Array<{id: string; name: string}>> | null};
const cpaFieldsLookup = {promise: null as Promise<Array<{id: string; name: string}>> | null};

export function makeCacheKey(kind: ResolvedEntityKind, id: string, scope?: string): string {
    return scope ? `${kind}:${scope}:${id}` : `${kind}:${id}`;
}

export function getCachedHint(cacheKey: string): ResolvedIdHint | undefined {
    return resolvedHints.get(cacheKey);
}

function fetchTeamName(teamId: string): Promise<string> {
    if (!isValidId(teamId)) {
        return Promise.resolve('');
    }
    let lookup = teamNameLookups.get(teamId);
    if (!lookup) {
        lookup = getTeamsByIds([teamId]).then(([team]) => {
            const name = team?.id === teamId && team.name ? escapeUnsafe(team.name) : '';
            if (!name) {
                teamNameLookups.delete(teamId);
            }
            return name;
        }).catch(() => {
            teamNameLookups.delete(teamId);
            return '';
        });
        teamNameLookups.set(teamId, lookup);
    }
    return lookup;
}

async function resolveDMHandle(channelName: string): Promise<string> {
    const parts = channelName.split('__').filter(isValidId);
    if (parts.length === 0) {
        return '';
    }
    const unique = [...new Set(parts)];
    try {
        const profiles = await getProfilesByIds(unique);
        const byId = new Map(profiles.filter((p) => unique.includes(p.id)).map((p) => [p.id, `@${escapeUnsafe(p.username)}`]));
        const names = unique.map((uid) => byId.get(uid)).filter((n): n is string => Boolean(n)).sort();
        if (names.length === unique.length) {
            return `DM: ${names.join(', ')}`;
        }
    } catch {
        // Fall through to unresolved.
    }
    return '';
}

async function resolveGMHandle(channelId: string): Promise<string> {
    try {
        const byChannel = await getProfilesInGroupChannels([channelId]);
        const profiles = byChannel?.[channelId];
        if (!Array.isArray(profiles) || profiles.length === 0) {
            return '';
        }
        const names = [...new Set(profiles.map((p) => `@${escapeUnsafe(p.username)}`))].sort();
        return `GM: ${names.join(', ')}`;
    } catch {
        return '';
    }
}

// Resolves a channel ID to a canonical, non-spoofable handle:
// public/private -> "~name · team_name" (never user-editable display_name);
// DM -> "DM: @user1, @user2"; GM -> "GM: @user1, @user2, ...".
export function fetchChannelHandle(channelId: string): Promise<string> {
    if (!isValidId(channelId)) {
        return Promise.resolve('');
    }
    let lookup = channelHandleLookups.get(channelId);
    if (!lookup) {
        lookup = (async () => {
            const channel = await getChannel(channelId);
            if (channel?.id !== channelId) {
                return '';
            }
            if (channel.type === 'D') {
                return resolveDMHandle(channel.name);
            }
            if (channel.type === 'G') {
                return resolveGMHandle(channelId);
            }
            if (!channel.name) {
                return '';
            }
            const team = channel.team_id && isValidId(channel.team_id) ? await fetchTeamName(channel.team_id) : '';
            const teamPart = team || (channel.team_id && isValidId(channel.team_id) ? channel.team_id : '');
            return [escapeUnsafe(`~${channel.name}`), teamPart].filter(Boolean).join(' · ');
        })().then((handle) => {
            if (!handle) {
                channelHandleLookups.delete(channelId);
            }
            return handle;
        }).catch(() => {
            channelHandleLookups.delete(channelId);
            return '';
        });
        channelHandleLookups.set(channelId, lookup);
    }
    return lookup;
}

async function fetchPostHint(postId: string): Promise<ResolvedIdHint | null> {
    const post = await getPost(postId);
    if (post?.id !== postId) {
        return null;
    }

    const [authorHandle, channelHandle] = await Promise.all([
        isValidId(post.user_id) ?
            getProfilesByIds([post.user_id]).then(([u]) => (u?.id === post.user_id ? `@${escapeUnsafe(u.username)}` : '')).catch(() => '') :
            Promise.resolve(''),
        isValidId(post.channel_id) ? fetchChannelHandle(post.channel_id) : Promise.resolve(''),
    ]);

    const handleParts = [authorHandle, channelHandle].filter(Boolean);
    const snippet = post.message ? clip(post.message) : '';
    if (handleParts.length === 0 && !snippet) {
        return null;
    }
    if (handleParts.length === 0) {
        return {detail: snippet};
    }
    return snippet ? {handle: handleParts.join(' · '), detail: snippet} : {handle: handleParts.join(' · ')};
}

async function fetchFileHint(fileId: string): Promise<ResolvedIdHint | null> {
    const info = await getFileInfo(fileId);
    if (info?.id !== fileId || !info.name) {
        return null;
    }
    const channelHandle = info.channel_id && isValidId(info.channel_id) ? await fetchChannelHandle(info.channel_id) : '';
    const handle = escapeUnsafe(info.name);
    return channelHandle ? {handle, detail: channelHandle} : {handle};
}

function fetchBookmarksForChannel(channelId: string) {
    let lookup = bookmarksByChannel.get(channelId);
    if (!lookup) {
        lookup = getChannelBookmarks(channelId).catch(() => {
            bookmarksByChannel.delete(channelId);
            return [];
        });
        bookmarksByChannel.set(channelId, lookup);
    }
    return lookup;
}

async function fetchBookmarkHint(bookmarkId: string, channelId?: string): Promise<ResolvedIdHint | null> {
    if (!channelId || !isValidId(channelId)) {
        return null;
    }
    const bookmarks = await fetchBookmarksForChannel(channelId);
    const match = bookmarks.find((b) => b.id === bookmarkId);
    if (!match) {
        return null;
    }
    const handle = escapeUnsafe(match.display_name || match.link_url || bookmarkId);
    const detail = match.link_url ? escapeUnsafe(match.link_url) : '';
    return detail && detail !== handle ? {handle, detail} : {handle};
}

function getCachedMyTeams() {
    if (!myTeamsLookup.promise) {
        myTeamsLookup.promise = getMyTeams().catch(() => {
            myTeamsLookup.promise = null;
            return [];
        });
    }
    return myTeamsLookup.promise;
}

async function fetchScheduledPostHint(scheduledPostId: string, channelId?: string): Promise<ResolvedIdHint | null> {
    const teamIds: string[] = [];
    if (channelId && isValidId(channelId)) {
        try {
            const ch = await getChannel(channelId);
            if (ch?.id === channelId && ch.team_id && isValidId(ch.team_id)) {
                teamIds.push(ch.team_id);
            }
        } catch {
            // Fall back to user's teams.
        }
    }
    if (teamIds.length === 0) {
        const teams = await getCachedMyTeams();
        for (const t of teams) {
            if (isValidId(t.id)) {
                teamIds.push(t.id);
            }
        }
    }
    if (teamIds.length === 0) {
        return null;
    }

    const settled = await Promise.allSettled(teamIds.map((tid) => getScheduledPosts(tid)));
    let match: {id: string; channel_id: string; message?: string} | null = null;
    for (const res of settled) {
        if (res.status !== 'fulfilled' || !res.value?.data) {
            continue;
        }
        const byChannel = res.value.data;
        for (const posts of Object.values(byChannel)) {
            if (!Array.isArray(posts)) {
                continue;
            }
            const candidate = posts.find((sp) => sp.id === scheduledPostId);
            if (candidate) {
                match = candidate;
                break;
            }
        }
        if (match) {
            break;
        }
    }
    if (!match) {
        return null;
    }

    const chHandle = isValidId(match.channel_id) ? await fetchChannelHandle(match.channel_id) : '';
    const snippet = match.message ? clip(match.message) : '';
    if (!chHandle && !snippet) {
        return null;
    }
    if (!chHandle) {
        return {detail: snippet};
    }
    return snippet ? {handle: chHandle, detail: snippet} : {handle: chHandle};
}

function getCachedCPAFields() {
    if (!cpaFieldsLookup.promise) {
        cpaFieldsLookup.promise = getCustomProfileAttributeFields().catch(() => {
            cpaFieldsLookup.promise = null;
            return [];
        });
    }
    return cpaFieldsLookup.promise;
}

async function fetchSingleRef(ref: ResolveRef): Promise<ResolvedIdHint | null> {
    switch (ref.kind) {
    case 'channel': {
        const handle = await fetchChannelHandle(ref.id);
        return handle ? {handle} : null;
    }
    case 'team': {
        const name = await fetchTeamName(ref.id);
        return name ? {handle: name} : null;
    }
    case 'post':
        return fetchPostHint(ref.id);
    case 'file':
        return fetchFileHint(ref.id);
    case 'bookmark':
        return fetchBookmarkHint(ref.id, ref.channelId);
    case 'scheduled_post':
        return fetchScheduledPostHint(ref.id, ref.channelId);
    case 'group': {
        const group = await getGroup(ref.id);
        return group?.id === ref.id && group.name ? {handle: `@${escapeUnsafe(group.name)}`} : null;
    }
    case 'role': {
        const role = await getRole(ref.id);
        return role?.id === ref.id && role.name ? {handle: escapeUnsafe(role.name)} : null;
    }
    case 'sidebar_category': {
        if (!ref.teamId || !isValidId(ref.teamId) || !isSafeCategoryId(ref.id)) {
            return null;
        }
        const cat = await getChannelCategory(ref.teamId, ref.id);
        return cat?.id === ref.id && cat.display_name ? {handle: escapeUnsafe(cat.display_name)} : null;
    }
    case 'agent': {
        const result = await getAgents();
        const match = result?.agents?.find((a) => a.id === ref.id);
        return match?.name ? {handle: `@${escapeUnsafe(match.name)}`} : null;
    }
    case 'service': {
        const services = await getServices();
        const match = services?.find((s) => s.id === ref.id);
        if (!match) {
            return null;
        }
        const label = match.type ? `${match.name} (${match.type})` : match.name;
        return {handle: escapeUnsafe(label)};
    }
    case 'skill': {
        const skills = await getSkills();
        const match = skills?.find((s) => s.id === ref.id);
        return match ? {handle: escapeUnsafe(match.name)} : null;
    }
    case 'conversation': {
        const conv = await getConversation(ref.id);
        if (conv?.id !== ref.id || !conv.title) {
            return null;
        }
        return {handle: escapeUnsafe(conv.title)};
    }
    case 'cpa_field': {
        const fields = await getCachedCPAFields();
        const match = fields.find((f) => f.id === ref.id);
        return match ? {handle: escapeUnsafe(match.name)} : null;
    }
    default:
        return null;
    }
}

async function fetchBatch(kind: ResolvedEntityKind, refs: ResolveRef[]): Promise<Array<[string, ResolvedIdHint]>> {
    if (kind === 'user') {
        const ids = refs.map((r) => r.id);
        const profiles = await getProfilesByIds(ids);
        const byId = new Map(profiles.filter((p) => ids.includes(p.id)).map((p) => [p.id, p.username]));
        return refs.flatMap((r) => {
            const username = byId.get(r.id);
            return username ? [[r.cacheKey, {handle: `@${escapeUnsafe(username)}`}] as [string, ResolvedIdHint]] : [];
        });
    }

    const settled = await Promise.allSettled(refs.map((r) => fetchSingleRef(r)));
    return settled.flatMap((result, idx) => (
        result.status === 'fulfilled' && result.value ?
            [[refs[idx].cacheKey, result.value] as [string, ResolvedIdHint]] :
            []
    ));
}

// Starts batched lookups for uncached refs and invokes onSettled(cacheKeys) as
// each batch settles (whether resolved or failed).
export function resolveIdRefs(refs: ResolveRef[], onSettled: (settledKeys: string[]) => void): void {
    const byKind = new Map<ResolvedEntityKind, ResolveRef[]>();
    const waitList = new Map<Promise<void>, string[]>();

    for (const ref of refs) {
        if (resolvedHints.has(ref.cacheKey)) {
            continue;
        }
        const existing = inflight.get(ref.cacheKey);
        if (existing) {
            const keys = waitList.get(existing) ?? [];
            keys.push(ref.cacheKey);
            waitList.set(existing, keys);
            continue;
        }
        const list = byKind.get(ref.kind) ?? [];
        list.push(ref);
        byKind.set(ref.kind, list);
    }

    byKind.forEach((kindRefs, kind) => {
        const keys = kindRefs.map((r) => r.cacheKey);
        const lookup = fetchBatch(kind, kindRefs).
            catch(() => [] as Array<[string, ResolvedIdHint]>).
            then((found) => {
                found.forEach(([cacheKey, hint]) => resolvedHints.set(cacheKey, hint));
                keys.forEach((k) => inflight.delete(k));
            });
        keys.forEach((k) => inflight.set(k, lookup));
        waitList.set(lookup, keys);
    });

    waitList.forEach((keys, lookup) => {
        lookup.then(() => onSettled(keys));
    });
}

export function clearResolvedIdCachesForTest(): void {
    resolvedHints.clear();
    inflight.clear();
    teamNameLookups.clear();
    channelHandleLookups.clear();
    bookmarksByChannel.clear();
    myTeamsLookup.promise = null;
    cpaFieldsLookup.promise = null;
}
