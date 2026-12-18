// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import manifest from './manifest';
import {getSkills, getPinnedSkillIds} from './selectors';

type SelectorState = Parameters<typeof getSkills>[0];

const makeState = (pluginState?: Record<string, unknown>) => ({
    [`plugins-${manifest.id}`]: pluginState,
}) as unknown as SelectorState;

describe('array selectors return stable references while unloaded', () => {
    const selectors = [
        {name: 'getSkills', select: getSkills},
        {name: 'getPinnedSkillIds', select: getPinnedSkillIds},
    ];

    const states = [
        {desc: 'null plugin state values', state: makeState({skills: null, pinnedSkillIds: null})},
        {desc: 'missing plugin state', state: makeState()},
    ];

    describe.each(selectors)('$name', ({select}) => {
        it.each(states)('returns the same empty array for $desc', ({state}) => {
            const first = select(state);
            const second = select(state);

            expect(first).toEqual([]);
            expect(second).toBe(first);
        });
    });

    it('returns the stored arrays once loaded', () => {
        const skills = [{id: 's1'}];
        const pinnedSkillIds = ['s1'];
        const state = makeState({skills, pinnedSkillIds});

        expect(getSkills(state)).toBe(skills);
        expect(getPinnedSkillIds(state)).toBe(pinnedSkillIds);
    });
});
