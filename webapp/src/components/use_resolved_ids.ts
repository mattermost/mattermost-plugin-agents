// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import {useEffect, useMemo, useState} from 'react';

import {isValidId} from '@/utils/ids';
import {bareToolName, originKind} from '@/utils/tool_identity';

import {
    EMBEDDED_TOOL_ID_SCHEMA,
    EmbeddedToolFieldDescriptor,
    MAX_RESOLVED_IDS_PER_KIND,
} from './embedded_tool_id_schema.generated';
import {
    ResolveRef,
    ResolvedEntityKind,
    ResolvedIdEntry,
    ResolvedIdHint,
    clearResolvedIdCachesForTest,
    getCachedHint,
    isSafeCategoryId,
    makeCacheKey,
    resolveIdRefs,
} from './resolved_id_fetchers';
import {JSONValue, ToolCall} from './tool_types';

export type {ResolvedEntityKind, ResolvedIdEntry, ResolvedIdHint};

export type ToolIdentity = Pick<ToolCall, 'name' | 'mcp_bare_name' | 'server_origin'>;

export interface ResolvedIdsResult {
    lookup: (fieldKey: string, rawValue: string, scopeKind?: ResolvedEntityKind) => ResolvedIdEntry | null;
    isResolving: boolean;
}

function getStringField(entriesMap: Map<string, JSONValue>, fieldName?: string): string | undefined {
    if (!fieldName) {
        return undefined; // eslint-disable-line no-undefined
    }
    const val = entriesMap.get(fieldName);
    return typeof val === 'string' && val !== '' ? val : undefined; // eslint-disable-line no-undefined
}

function stripLeadingPrefix(value: string, prefix: string): string {
    return value.startsWith(prefix) ? value.slice(prefix.length) : value;
}

// Resolves the concrete entity kind + normalized ID for a single scalar value
// under a tool's schema descriptor. Returns null when the value is a plain
// non-ID (e.g. a normal username in `dm.username`) or invalid/unsafe for API
// interpolation (e.g. path traversal strings).
function buildScalarRef(
    desc: EmbeddedToolFieldDescriptor,
    rawValue: string,
    entriesMap: Map<string, JSONValue>,
): ResolveRef | null {
    switch (desc.kind) {
    case 'user':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('user', rawValue), kind: 'user', id: rawValue} : null;
    case 'user_or_username': {
        const stripped = stripLeadingPrefix(rawValue.trim(), '@');
        return isValidId(stripped) ? {cacheKey: makeCacheKey('user', stripped), kind: 'user', id: stripped} : null;
    }
    case 'channel':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('channel', rawValue), kind: 'channel', id: rawValue} : null;
    case 'channel_or_name': {
        const stripped = stripLeadingPrefix(rawValue.trim(), '~');
        return isValidId(stripped) ? {cacheKey: makeCacheKey('channel', stripped), kind: 'channel', id: stripped} : null;
    }
    case 'team':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('team', rawValue), kind: 'team', id: rawValue} : null;
    case 'post':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('post', rawValue), kind: 'post', id: rawValue} : null;
    case 'file':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('file', rawValue), kind: 'file', id: rawValue} : null;
    case 'bookmark': {
        if (!isValidId(rawValue)) {
            return null;
        }
        const channelId = getStringField(entriesMap, desc.channelField);
        return {
            cacheKey: makeCacheKey('bookmark', rawValue, channelId ?? ''),
            kind: 'bookmark',
            id: rawValue,
            ...(channelId ? {channelId} : {}),
        };
    }
    case 'scheduled_post': {
        if (!isValidId(rawValue)) {
            return null;
        }
        const channelId = getStringField(entriesMap, desc.channelField);
        return {
            cacheKey: makeCacheKey('scheduled_post', rawValue, channelId ?? ''),
            kind: 'scheduled_post',
            id: rawValue,
            ...(channelId ? {channelId} : {}),
        };
    }
    case 'group':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('group', rawValue), kind: 'group', id: rawValue} : null;
    case 'syncable': {
        if (!isValidId(rawValue)) {
            return null;
        }
        const syncType = getStringField(entriesMap, desc.typeField);
        if (syncType === 'channel') {
            return {cacheKey: makeCacheKey('channel', rawValue), kind: 'channel', id: rawValue};
        }
        if (syncType === 'team') {
            return {cacheKey: makeCacheKey('team', rawValue), kind: 'team', id: rawValue};
        }

        // Unknown/missing syncable_type: emit an unresolvable channel ref so the
        // UI surfaces an explicit "Unresolved ID" badge rather than silence.
        return {cacheKey: makeCacheKey('bookmark', rawValue, 'invalid-syncable'), kind: 'bookmark', id: rawValue};
    }
    case 'role':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('role', rawValue), kind: 'role', id: rawValue} : null;
    case 'sidebar_category': {
        if (!isSafeCategoryId(rawValue)) {
            return null;
        }
        const teamId = getStringField(entriesMap, desc.teamField);
        return {
            cacheKey: makeCacheKey('sidebar_category', rawValue, teamId ?? ''),
            kind: 'sidebar_category',
            id: rawValue,
            ...(teamId ? {teamId} : {}),
        };
    }
    case 'agent':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('agent', rawValue), kind: 'agent', id: rawValue} : null;
    case 'service':
        return rawValue.length > 0 ? {cacheKey: makeCacheKey('service', rawValue), kind: 'service', id: rawValue} : null;
    case 'skill':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('skill', rawValue), kind: 'skill', id: rawValue} : null;
    case 'conversation':
        return isValidId(rawValue) ? {cacheKey: makeCacheKey('conversation', rawValue), kind: 'conversation', id: rawValue} : null;
    default:
        return null;
    }
}

export function preferenceItemEntityKind(category: unknown): ResolvedEntityKind | null {
    if (category === 'flagged_post') {
        return 'post';
    }
    if (category === 'favorite_channel') {
        return 'channel';
    }
    return null;
}

function collectRefs(
    entries: Array<[string, JSONValue]>,
    toolSchema: Readonly<Record<string, EmbeddedToolFieldDescriptor>>,
): {refs: ResolveRef[]; refByFieldAndValue: Map<string, ResolveRef>; cappedFieldValues: Set<string>} {
    const entriesMap = new Map<string, JSONValue>(entries);
    const uniqueRefs = new Map<string, ResolveRef>();
    const perKind = new Map<ResolvedEntityKind, number>();
    const refByFieldAndValue = new Map<string, ResolveRef>();
    const cappedFieldValues = new Set<string>();

    const addRef = (fieldKey: string, lookupValue: string, ref: ResolveRef | null) => {
        if (!ref) {
            return;
        }
        const mapKey = `${fieldKey}\0${ref.kind}\0${lookupValue}`;
        if (uniqueRefs.has(ref.cacheKey)) {
            refByFieldAndValue.set(mapKey, uniqueRefs.get(ref.cacheKey)!);
            return;
        }
        const count = perKind.get(ref.kind) ?? 0;
        if (count >= MAX_RESOLVED_IDS_PER_KIND) {
            cappedFieldValues.add(mapKey);
            return;
        }
        uniqueRefs.set(ref.cacheKey, ref);
        perKind.set(ref.kind, count + 1);
        refByFieldAndValue.set(mapKey, ref);
    };

    for (const [key, value] of entries) {
        const desc = toolSchema[key];
        if (!desc) {
            continue;
        }

        if (desc.kind === 'cpa_field_map') {
            if (value != null && typeof value === 'object' && !Array.isArray(value)) {
                for (const fieldId of Object.keys(value)) {
                    if (isValidId(fieldId)) {
                        addRef(key, fieldId, {cacheKey: makeCacheKey('cpa_field', fieldId), kind: 'cpa_field', id: fieldId});
                    }
                }
            }
            continue;
        }

        if (desc.kind === 'preference_list') {
            if (Array.isArray(value)) {
                for (const item of value) {
                    if (item != null && typeof item === 'object' && !Array.isArray(item)) {
                        const pref = item as {[k: string]: JSONValue};
                        const entityKind = preferenceItemEntityKind(pref.category);
                        if (entityKind && typeof pref.name === 'string' && isValidId(pref.name)) {
                            addRef(key, pref.name, {
                                cacheKey: makeCacheKey(entityKind, pref.name),
                                kind: entityKind,
                                id: pref.name,
                            });
                        }
                    }
                }
            }
            continue;
        }

        if (typeof value === 'string') {
            addRef(key, value, buildScalarRef(desc, value, entriesMap));
        } else if (Array.isArray(value)) {
            for (const item of value) {
                if (typeof item === 'string') {
                    addRef(key, item, buildScalarRef(desc, item, entriesMap));
                }
            }
        }
    }

    return {refs: [...uniqueRefs.values()], refByFieldAndValue, cappedFieldValues};
}

/**
 * Schema-driven client-side ID resolver for embedded Mattermost MCP tools.
 * Uses the generated EMBEDDED_TOOL_ID_SCHEMA manifest and the viewer's own
 * Client4 session so permissions are always enforced by Mattermost itself.
 *
 * Returns a lookup function yielding loading/resolved/unresolved state per ID
 * plus an `isResolving` flag that is synchronously true on first render while
 * any lookup is still in flight (locking Accept until every ID settles).
 */
export function useResolvedIds(
    entries: Array<[string, JSONValue]>,
    tool?: ToolIdentity,
    enabled = true,
): ResolvedIdsResult {
    const toolSchema = useMemo(() => {
        if (!enabled || !tool || originKind(tool.server_origin) !== 'embedded') {
            return null;
        }
        return EMBEDDED_TOOL_ID_SCHEMA[bareToolName(tool)] ?? null;
    }, [enabled, tool]);

    const {refs, refByFieldAndValue, cappedFieldValues} = useMemo(() => {
        if (!toolSchema) {
            return {
                refs: [] as ResolveRef[],
                refByFieldAndValue: new Map<string, ResolveRef>(),
                cappedFieldValues: new Set<string>(),
            };
        }
        return collectRefs(entries, toolSchema);
    }, [entries, toolSchema]);

    // Track cacheKeys that settled during this hook's lifetime (resolved or
    // failed) so unresolved IDs transition cleanly from loading -> unresolved
    // without caching failures globally across future cards. A separate version
    // counter forces a re-render when a retried lookup populates resolvedHints
    // for a key already present in settledKeys.
    const [settledKeys, setSettledKeys] = useState<Set<string>>(() => new Set());
    const [, setVersion] = useState(0);
    const refsKey = refs.map((r) => r.cacheKey).sort().join(',');

    useEffect(() => {
        if (refs.length === 0) {
            return undefined; // eslint-disable-line no-undefined
        }
        let mounted = true;
        resolveIdRefs(refs, (newlySettled) => {
            if (!mounted) {
                return;
            }
            setSettledKeys((prev) => {
                let changed = false;
                for (const k of newlySettled) {
                    if (!prev.has(k)) {
                        changed = true;
                        break;
                    }
                }
                if (!changed) {
                    return prev;
                }
                const next = new Set(prev);
                for (const k of newlySettled) {
                    next.add(k);
                }
                return next;
            });
            setVersion((v) => v + 1);
        });
        return () => {
            mounted = false;
        };

        // refs is derived from refsKey; keying on refsKey avoids restarting
        // lookups when unrelated entries re-render.
        // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [refsKey]);

    const isResolving = refs.some((r) => !getCachedHint(r.cacheKey) && !settledKeys.has(r.cacheKey));

    const lookup = (fieldKey: string, rawValue: string, scopeKind?: ResolvedEntityKind): ResolvedIdEntry | null => {
        if (!toolSchema) {
            return null;
        }
        let ref: ResolveRef | null = null;
        if (scopeKind) {
            const exactKey = `${fieldKey}\0${scopeKind}\0${rawValue}`;
            ref = refByFieldAndValue.get(exactKey) ?? null;
            if (!ref && cappedFieldValues.has(exactKey)) {
                return {status: 'unresolved'};
            }
        } else {
            const desc = toolSchema[fieldKey];
            if (!desc) {
                return null;
            }
            const prefix = `${fieldKey}\0`;
            const suffix = `\0${rawValue}`;
            for (const [k, candidate] of refByFieldAndValue) {
                if (k.startsWith(prefix) && k.endsWith(suffix)) {
                    ref = candidate;
                    break;
                }
            }
            if (!ref) {
                for (const k of cappedFieldValues) {
                    if (k.startsWith(prefix) && k.endsWith(suffix)) {
                        return {status: 'unresolved'};
                    }
                }
            }
        }
        if (!ref) {
            return null;
        }
        const hint = getCachedHint(ref.cacheKey);
        if (hint) {
            return {status: 'resolved', hint};
        }
        if (settledKeys.has(ref.cacheKey)) {
            return {status: 'unresolved'};
        }
        return {status: 'loading'};
    };

    return {lookup, isResolving};
}

export function clearResolvedIdsForTest() {
    clearResolvedIdCachesForTest();
}
