// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React from 'react';

export type FakeAdvancedTextEditorProps = {
    location: string;
    channelId: string;
    rootId: string;
    placeholder?: string;
    afterSubmit?: (result: {created?: {id?: string}}) => void;
    [prop: string]: unknown;
};

// Every props object the fake rendered with, newest last.
export const fakeAdvancedTextEditorRenders: FakeAdvancedTextEditorProps[] = [];

export const lastAdvancedTextEditorProps = () => fakeAdvancedTextEditorRenders[fakeAdvancedTextEditorRenders.length - 1];

// Stands in for the host AdvancedTextEditor (window.Components): records its
// props and renders a marker with the placeholder, so a test can check where
// it posts and drive afterSubmit as the host does after a submit.
export const FakeAdvancedTextEditor = (props: FakeAdvancedTextEditorProps) => {
    fakeAdvancedTextEditorRenders.push(props);
    return (
        <div
            data-testid='host-advanced-text-editor'
            data-channel-id={props.channelId}
        >
            {props.placeholder}
        </div>
    );
};
