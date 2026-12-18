// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useMemo, useState} from 'react';
import styled from 'styled-components';
import {FormattedMessage} from 'react-intl';

import {Button} from '@mattermost/compass-ui/components/button';
import {Tag} from '@mattermost/compass-ui/components/tag';

import {JSONValue, ToolCall} from './tool_types';
import {
    ResolvedEntityKind,
    ResolvedIdEntry,
    ResolvedIdsResult,
    ToolIdentity,
    preferenceItemEntityKind,
    useResolvedIds,
} from './use_resolved_ids';

// Values longer than this (characters) are clamped behind the card-level
// "Show more" toggle. Applies to string values and inline JSON blocks.
const CLAMP_CHAR_THRESHOLD = 160;

const Container = styled.div`
    margin-top: var(--spacing-md);
    display: flex;
    flex-direction: column;
    gap: var(--spacing-sm);
`;

const NoParams = styled.div`
    font-size: 13px;
    font-weight: 400;
    line-height: 18px;
    color: rgba(var(--center-channel-color-rgb), 0.56);
`;

// Two-column label/value grid per the tool-card designs: bold labels left,
// values right, columns aligned across rows.
const FieldList = styled.div`
    display: grid;
    grid-template-columns: minmax(96px, max-content) 1fr;
    column-gap: var(--spacing-xxl);
    row-gap: var(--spacing-md);
    align-items: baseline;
`;

// display: contents so the label and value become sibling grid cells while
// each field stays one component.
const Field = styled.div`
    display: contents;
`;

const FieldLabel = styled.span`
    font-size: 13px;
    font-weight: 600;
    line-height: 20px;
    color: var(--center-channel-color);
`;

const ValueCell = styled.div`
    min-width: 0;
`;

// Plain text, never formatText/markdown: LLM-supplied values must not become
// a link-spoofing surface.
const StringValue = styled.span<{$clamped: boolean}>`
    font-size: 13px;
    font-weight: 400;
    line-height: 20px;
    color: rgba(var(--center-channel-color-rgb), 0.9);
    white-space: pre-wrap;
    overflow-wrap: anywhere;

    ${(props) => props.$clamped && `
        display: -webkit-box;
        -webkit-line-clamp: 3;
        -webkit-box-orient: vertical;
        overflow: hidden;
    `}
`;

const PillRow = styled.div`
    display: flex;
    flex-wrap: wrap;
    gap: var(--spacing-xs);
`;

// Compact pill for scalars and primitive-array items. Pills never carry an
// icon/avatar — that styling is reserved for resolved entity chips, so raw
// model values can't be mistaken for verified entities.
const ValuePill = styled.span`
    display: inline-flex;
    align-items: center;
    max-width: 100%;
    padding: 1px 6px;
    border-radius: 4px;
    background: rgba(var(--center-channel-color-rgb), 0.08);
    font-family: var(--font-family-monospace, monospace);
    font-size: 12px;
    line-height: 16px;
    color: rgba(var(--center-channel-color-rgb), 0.9);
    overflow-wrap: anywhere;
`;

const InlineJson = styled.pre<{$clamped: boolean}>`
    margin: 0;
    padding: var(--spacing-sm);
    border-radius: 4px;
    background: rgba(var(--center-channel-color-rgb), 0.04);
    font-family: var(--font-family-monospace, monospace);
    font-size: 11px;
    line-height: 16px;
    color: rgba(var(--center-channel-color-rgb), 0.9);
    white-space: pre-wrap;
    overflow-wrap: anywhere;

    ${(props) => props.$clamped && `
        display: -webkit-box;
        -webkit-line-clamp: 6;
        -webkit-box-orient: vertical;
        overflow: hidden;
    `}
`;

const RawJson = styled.pre`
    margin: 0;
    padding: var(--spacing-sm);
    border-radius: 4px;
    background: rgba(var(--center-channel-color-rgb), 0.04);
    font-family: var(--font-family-monospace, monospace);
    font-size: 11px;
    line-height: 16px;
    color: rgba(var(--center-channel-color-rgb), 0.9);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
`;

const ToggleRow = styled.div`
    display: flex;
    gap: var(--spacing-md);
`;

const IdGroup = styled.span`
    display: inline-flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: var(--spacing-xs);
    max-width: 100%;
`;

// Canonical verified identifier rendered in its own node, separate from any
// secondary detail text so user-authored content cannot imitate the handle.
export const VerifiedIdHandle = styled.span`
    display: inline-flex;
    align-items: center;
    padding: 1px 6px;
    border-radius: 4px;
    background: rgba(var(--button-bg-rgb), 0.1);
    font-size: 12px;
    font-weight: 600;
    line-height: 18px;
    color: var(--center-channel-color);
    overflow-wrap: anywhere;
`;

export const IdHintDetail = styled.span`
    font-size: 12px;
    line-height: 20px;
    color: rgba(var(--center-channel-color-rgb), 0.56);
    overflow-wrap: anywhere;
`;

const ResolvingLabel = styled.span`
    font-size: 12px;
    line-height: 20px;
    font-style: italic;
    color: rgba(var(--center-channel-color-rgb), 0.56);
`;

const NestedResolvedList = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xs);
    margin-top: var(--spacing-xs);
`;

export function toolArgumentEntries(args: ToolCall['arguments']): Array<[string, JSONValue]> {
    if (args == null || typeof args !== 'object' || Array.isArray(args)) {
        return [];
    }
    return Object.entries(args as {[key: string]: JSONValue});
}

export function isEmptyToolArgumentsObject(argumentsValue: ToolCall['arguments']): boolean {
    return argumentsValue != null &&
        typeof argumentsValue === 'object' &&
        !Array.isArray(argumentsValue) &&
        Object.keys(argumentsValue).length === 0;
}

// hasInspectableArguments reports whether the arguments warrant a "View raw"
// toggle (a non-empty JSON object).
export function hasInspectableArguments(argumentsValue: ToolCall['arguments']): boolean {
    return argumentsValue != null &&
        typeof argumentsValue === 'object' &&
        !Array.isArray(argumentsValue) &&
        Object.keys(argumentsValue).length > 0;
}

function isPrimitive(value: JSONValue): value is string | number | boolean | null {
    return value === null || typeof value !== 'object';
}

/** Prettify an argument key: underscores → spaces, Title Case each word. */
function prettifyKey(key: string): string {
    return key.
        replace(/_/g, ' ').
        split(' ').
        map((word) => (word ? word.charAt(0).toUpperCase() + word.slice(1) : word)).
        join(' ');
}

function scalarText(value: string | number | boolean | null): string {
    if (value === null) {
        return 'null';
    }
    return String(value);
}

// A field's value is "long" (clampable behind Show more) when it is a
// multi-line/large string or a large inline JSON block. Scalars and
// primitive-array pills are always short.
function isLongValue(value: JSONValue): boolean {
    if (typeof value === 'string') {
        return value.length > CLAMP_CHAR_THRESHOLD || value.includes('\n');
    }
    if (value !== null && typeof value === 'object') {
        const isPrimitiveArray = Array.isArray(value) && value.every(isPrimitive);
        if (isPrimitiveArray) {
            return false;
        }
        return JSON.stringify(value, null, 2).length > CLAMP_CHAR_THRESHOLD;
    }
    return false;
}

export const ResolvedIdBadge: React.FC<{entry: ResolvedIdEntry}> = ({entry}) => {
    if (entry.status === 'loading') {
        return (
            <ResolvingLabel data-testid='tool-id-resolving'>
                <FormattedMessage
                    id='ai.tool_call.id_resolving'
                    defaultMessage='Resolving…'
                />
            </ResolvingLabel>
        );
    }
    if (entry.status === 'unresolved') {
        return (
            <Tag
                type='warning'
                size='x-small'
                data-testid='tool-id-unresolved'
                label={
                    <FormattedMessage
                        id='ai.tool_call.id_unresolved'
                        defaultMessage='Unresolved ID'
                    />
                }
            />
        );
    }
    return (
        <>
            {entry.hint.handle && (
                <VerifiedIdHandle data-testid='tool-id-handle'>{entry.hint.handle}</VerifiedIdHandle>
            )}
            {entry.hint.detail && (
                <IdHintDetail data-testid='tool-id-detail'>{entry.hint.detail}</IdHintDetail>
            )}
        </>
    );
};

interface FieldValueProps {
    value: JSONValue;
    clamped: boolean;
    resolveId: (id: string, scopeKind?: ResolvedEntityKind) => ResolvedIdEntry | null;
}

function collectNestedResolved(
    value: JSONValue,
    resolveId: (id: string, scopeKind?: ResolvedEntityKind) => ResolvedIdEntry | null,
): Array<{raw: string; entry: ResolvedIdEntry}> {
    const out: Array<{raw: string; entry: ResolvedIdEntry}> = [];
    if (value != null && typeof value === 'object' && !Array.isArray(value)) {
        for (const k of Object.keys(value)) {
            const entry = resolveId(k, 'cpa_field');
            if (entry) {
                out.push({raw: k, entry});
            }
        }
    } else if (Array.isArray(value)) {
        for (const item of value) {
            if (item != null && typeof item === 'object' && !Array.isArray(item)) {
                const pref = item as {[k: string]: JSONValue};
                const kind = preferenceItemEntityKind(pref.category);
                if (kind && typeof pref.name === 'string') {
                    const entry = resolveId(pref.name, kind);
                    if (entry) {
                        out.push({raw: pref.name, entry});
                    }
                }
            }
        }
    }
    return out;
}

// The raw ID is always kept visible; a resolved canonical handle or unresolved
// warning renders in separate elements alongside it.
const FieldValue: React.FC<FieldValueProps> = ({value, clamped, resolveId}) => {
    if (typeof value === 'string') {
        const entry = resolveId(value);
        if (!entry) {
            return <StringValue $clamped={clamped}>{value}</StringValue>;
        }
        return (
            <IdGroup>
                <StringValue $clamped={clamped}>{value}</StringValue>
                <ResolvedIdBadge entry={entry}/>
            </IdGroup>
        );
    }
    if (isPrimitive(value)) {
        return <ValuePill>{scalarText(value)}</ValuePill>;
    }
    if (Array.isArray(value) && value.every(isPrimitive)) {
        if (value.length === 0) {
            return <ValuePill>{'[]'}</ValuePill>;
        }
        return (
            <PillRow>
                {value.map((item, idx) => {
                    const entry = typeof item === 'string' ? resolveId(item) : null;
                    if (!entry) {
                        return <ValuePill key={idx}>{scalarText(item)}</ValuePill>;
                    }
                    return (
                        <IdGroup key={idx}>
                            <ValuePill>{scalarText(item)}</ValuePill>
                            <ResolvedIdBadge entry={entry}/>
                        </IdGroup>
                    );
                })}
            </PillRow>
        );
    }

    const nestedResolved = collectNestedResolved(value, resolveId);
    return (
        <>
            <InlineJson $clamped={clamped}>{JSON.stringify(value, null, 2)}</InlineJson>
            {nestedResolved.length > 0 && (
                <NestedResolvedList>
                    {nestedResolved.map(({raw, entry}, idx) => (
                        <IdGroup key={`${raw}-${idx}`}>
                            <ValuePill>{raw}</ValuePill>
                            <ResolvedIdBadge entry={entry}/>
                        </IdGroup>
                    ))}
                </NestedResolvedList>
            )}
        </>
    );
};

// ToolArgumentsRaw renders the exact pretty-printed JSON payload, shown by the
// card shell's "View raw" toggle.
export const ToolArgumentsRaw: React.FC<{arguments: ToolCall['arguments']}> = ({arguments: args}) => {
    if (args == null) {
        return null;
    }
    return (
        <Container>
            <RawJson>{JSON.stringify(args, null, 2)}</RawJson>
        </Container>
    );
};

interface JsonFieldListProps {
    entries: Array<[string, JSONValue]>;
    tool?: ToolIdentity;
    resolved?: ResolvedIdsResult;
}

// Labeled two-column field list over a JSON object, with a single "Show more"
// that expands all clamped values at once.
const JsonFieldList: React.FC<JsonFieldListProps> = ({entries, tool, resolved}) => {
    const [expanded, setExpanded] = useState(false);
    const hasClampable = entries.some(([, value]) => isLongValue(value));
    const localResolved = useResolvedIds(entries, tool, !resolved);
    const activeResolved = resolved ?? localResolved;

    return (
        <Container>
            <FieldList>
                {entries.map(([key, value]) => (
                    <Field key={key}>
                        <FieldLabel>{prettifyKey(key)}</FieldLabel>
                        <ValueCell>
                            <FieldValue
                                value={value}
                                clamped={!expanded && isLongValue(value)}
                                resolveId={(id, scopeKind) => activeResolved.lookup(key, id, scopeKind)}
                            />
                        </ValueCell>
                    </Field>
                ))}
            </FieldList>

            {hasClampable && (
                <ToggleRow>
                    <Button
                        emphasis='link'
                        size='x-small'
                        onClick={() => setExpanded((prev) => !prev)}
                    >
                        {expanded ? (
                            <FormattedMessage
                                id='ai.tool_call.show_less'
                                defaultMessage='Show less'
                            />
                        ) : (
                            <FormattedMessage
                                id='ai.tool_call.show_more'
                                defaultMessage='Show more'
                            />
                        )}
                    </Button>
                </ToggleRow>
            )}
        </Container>
    );
};

/**
 * Renders a tool result with the same generic treatment as arguments: a JSON
 * object result becomes the labeled field list; anything else renders as
 * clamped plain text (never through formatText/markdown — results can embed
 * hostile content).
 */
export const ToolResultBody: React.FC<{result: string}> = ({result}) => {
    const [expanded, setExpanded] = useState(false);

    const jsonEntries = useMemo<Array<[string, JSONValue]> | null>(() => {
        try {
            const parsed = JSON.parse(result);
            if (parsed != null && typeof parsed === 'object' && !Array.isArray(parsed)) {
                return Object.entries(parsed as {[key: string]: JSONValue});
            }
        } catch {
            // Not JSON — plain text below.
        }
        return null;
    }, [result]);

    if (jsonEntries) {
        return <JsonFieldList entries={jsonEntries}/>;
    }

    const isLong = result.length > CLAMP_CHAR_THRESHOLD || result.split('\n').length > 3;
    return (
        <Container>
            <StringValue $clamped={isLong && !expanded}>{result}</StringValue>
            {isLong && (
                <ToggleRow>
                    <Button
                        emphasis='link'
                        size='x-small'
                        onClick={() => setExpanded((prev) => !prev)}
                    >
                        {expanded ? (
                            <FormattedMessage
                                id='ai.tool_call.show_less'
                                defaultMessage='Show less'
                            />
                        ) : (
                            <FormattedMessage
                                id='ai.tool_call.show_more'
                                defaultMessage='Show more'
                            />
                        )}
                    </Button>
                </ToggleRow>
            )}
        </Container>
    );
};

interface ToolArgumentsProps {
    arguments: ToolCall['arguments'];
    tool?: ToolIdentity;
    resolved?: ResolvedIdsResult;
}

/**
 * Renders a tool call's arguments as a labeled field list with a card-level
 * "Show more" that expands all clamped values at once. Values render as plain
 * text only. The "View raw" toggle lives on ToolCardShell.
 */
const ToolArguments: React.FC<ToolArgumentsProps> = ({arguments: args, tool, resolved}) => {
    // Insertion key order — identical bytes on the live and persisted paths,
    // so the layout doesn't shift when a post reloads.
    const entries = useMemo<Array<[string, JSONValue]>>(() => toolArgumentEntries(args), [args]);

    // Redacted (non-requester) or absent arguments: render nothing.
    if (args == null) {
        return null;
    }

    if (isEmptyToolArgumentsObject(args)) {
        return (
            <Container>
                <NoParams>
                    <FormattedMessage
                        id='ai.tool_call.no_parameters_required'
                        defaultMessage='No parameters required'
                    />
                </NoParams>
            </Container>
        );
    }

    // Non-object args (unexpected shape): show the raw payload verbatim.
    if (entries.length === 0) {
        return <ToolArgumentsRaw arguments={args}/>;
    }

    return (
        <JsonFieldList
            entries={entries}
            {...(tool ? {tool} : {})}
            {...(resolved ? {resolved} : {})}
        />
    );
};

export default ToolArguments;
