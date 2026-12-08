// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

// start and end are character offsets of the segment in the message; a UI
// segment's range includes its fence lines.
import type {Annotation} from '../citations/types';

export type MessageSegment =
    | {type: 'markdown'; text: string; start: number; end: number}
    | {type: 'ui'; source: string; closed: boolean; start: number; end: number};

const FENCE_OPEN = /^ {0,3}(`{3,}|~{3,})[\t\f\r ]*([^\t\f\r `]*)[\t\f\r ]*$/;
const UI_LANGUAGES = new Set(['openui-lang', 'openui']);

const isFenceClose = (line: string, fence: string) => {
    const trimmed = line.trim();
    return trimmed.length >= fence.length && trimmed[0] === fence[0] && (/^(`+|~+)$/).test(trimmed);
};

/**
 * Splits a markdown message into prose and OpenUI Lang fenced blocks. Fences of
 * other languages are left intact, including any OpenUI fence nested inside
 * them. An unterminated UI fence (mid-stream) runs to the end of the message.
 */
export function splitGenerativeUI(message: string): MessageSegment[] {
    const segments: MessageSegment[] = [];
    const lines = message.split('\n');

    let markdown: string[] = [];
    let markdownStart = 0;
    let ui: string[] | null = null;
    let uiStart = 0;
    let fence = '';
    let insideOtherFence = false;
    let pos = 0;

    const flushMarkdown = () => {
        const text = markdown.join('\n');
        if (text.trim() !== '') {
            segments.push({type: 'markdown', text, start: markdownStart, end: markdownStart + text.length});
        }
        markdown = [];
    };
    const pushMarkdown = (line: string, lineStart: number) => {
        if (markdown.length === 0) {
            markdownStart = lineStart;
        }
        markdown.push(line);
    };

    for (const line of lines) {
        const lineStart = pos;
        pos += line.length + 1;

        if (ui) {
            if (isFenceClose(line, fence)) {
                segments.push({type: 'ui', source: ui.join('\n'), closed: true, start: uiStart, end: lineStart + line.length});
                ui = null;
            } else {
                ui.push(line);
            }
            continue;
        }

        if (insideOtherFence) {
            pushMarkdown(line, lineStart);
            if (isFenceClose(line, fence)) {
                insideOtherFence = false;
            }
            continue;
        }

        const open = FENCE_OPEN.exec(line);
        if (open) {
            fence = open[1];
            if (UI_LANGUAGES.has(open[2].toLowerCase())) {
                flushMarkdown();
                ui = [];
                uiStart = lineStart;
                continue;
            }
            insideOtherFence = true;
        }
        pushMarkdown(line, lineStart);
    }

    flushMarkdown();
    if (ui) {
        segments.push({type: 'ui', source: ui.join('\n'), closed: false, start: uiStart, end: message.length});
    }

    return segments;
}

/**
 * The index of each round's first UI block among the closed UI blocks of
 * the whole reply, matching the server's genui.ClosedBlocks per round. An
 * unterminated block takes no index.
 */
export function closedBlockOffsets(rounds: Array<{id: string; text: string}>): Map<string, number> {
    const offsets = new Map<string, number>();
    let count = 0;
    for (const round of rounds) {
        offsets.set(round.id, count);
        count += splitGenerativeUI(round.text).filter((segment) => segment.type === 'ui' && segment.closed).length;
    }
    return offsets;
}

/**
 * Moves annotations, whose offsets index the whole message, into the markdown
 * segments, where citation chips render. One that ends inside or right after a
 * UI block goes to the end of the prose before it, or the start of the prose
 * after it when there is none. Returns each markdown segment's annotations by
 * segment index, with offsets into that segment's text.
 */
export function placeAnnotations(segments: MessageSegment[], annotations: Annotation[]): Map<number, Annotation[]> {
    const placed = new Map<number, Annotation[]>();
    const markdownIndexes = segments.flatMap((segment, index) => (segment.type === 'markdown' ? [index] : []));
    if (markdownIndexes.length === 0) {
        return placed;
    }

    for (const annotation of annotations) {
        const before = markdownIndexes.filter((index) => segments[index].start <= annotation.end_index).pop();
        const target = before ?? markdownIndexes[0];
        const segment = segments[target];
        const length = segment.end - segment.start;
        let offset = 0;
        if (before !== undefined) { // eslint-disable-line no-undefined
            offset = Math.min(annotation.end_index - segment.start, length);
        }
        placed.set(target, [...(placed.get(target) ?? []), {...annotation, end_index: offset}]);
    }
    return placed;
}
