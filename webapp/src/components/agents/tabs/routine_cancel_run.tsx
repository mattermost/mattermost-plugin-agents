// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useState} from 'react';
import {FormattedMessage, useIntl} from 'react-intl';
import {CloseCircleOutlineIcon} from '@mattermost/compass-icons/components';

import {Button} from '@mattermost/compass-ui/components/button';
import {Icon} from '@mattermost/compass-ui/components/icon';

import ConfirmationDialog from '@/components/confirmation_dialog';
import {Routine} from '@/types';

type CancelTarget = {
    id: string;
    title: string;
};

type Options<T extends CancelTarget> = {
    cancelRun: (item: T) => Promise<Routine>;
    onCanceled: (item: T, updated: Routine) => void;
    onError: (message: string) => void;
    setBusyId: (id: string | null) => void;
    busy: boolean;
    isMounted: () => boolean;
};

const statusCodeOf = (err: unknown): number | null => {
    const code = (err as {status_code?: unknown})?.status_code;
    return typeof code === 'number' ? code : null;
};

/**
 * Confirm-then-cancel flow for a running Routine fire. Returns the row action
 * trigger and the confirmation dialog to render once per list.
 */
export const useRoutineCancelRun = <T extends CancelTarget>({
    cancelRun,
    onCanceled,
    onError,
    setBusyId,
    busy,
    isMounted,
}: Options<T>) => {
    const intl = useIntl();
    const [pending, setPending] = useState<T | null>(null);

    const confirm = async () => {
        if (!pending || busy) {
            return;
        }
        const item = pending;
        setPending(null);
        setBusyId(item.id);
        try {
            const updated = await cancelRun(item);
            if (isMounted()) {
                onCanceled(item, updated);
            }
        } catch (err: unknown) {
            if (isMounted()) {
                onError(statusCodeOf(err) === 409 ?
                    intl.formatMessage({defaultMessage: 'This run already finished.'}) :
                    intl.formatMessage({defaultMessage: 'Failed to cancel the run. Try again.'}),
                );
            }
        } finally {
            if (isMounted()) {
                setBusyId(null);
            }
        }
    };

    const dialog = (
        <ConfirmationDialog
            show={Boolean(pending)}
            title={<FormattedMessage defaultMessage='Cancel this run?'/>}
            message={(
                <FormattedMessage
                    defaultMessage='{title} stops now and this run is recorded as failed (canceled). Future runs stay scheduled.'
                    values={{title: <strong>{pending?.title || intl.formatMessage({defaultMessage: 'Untitled Routine'})}</strong>}}
                />
            )}
            confirmButtonText={<FormattedMessage defaultMessage='Cancel run'/>}
            cancelButtonText={<FormattedMessage defaultMessage='Keep running'/>}
            isDestructive={true}
            confirmPending={busy}
            onConfirm={() => {
                confirm().catch(() => {
                    // Error is shown on the list notice.
                });
            }}
            onCancel={() => setPending(null)}
        />
    );

    return {requestCancel: setPending, dialog};
};

type ButtonProps = {
    onClick: () => void;
    disabled: boolean;
};

/** Row action shown only while the Routine has a running fire. */
export const RoutineCancelRunButton = ({onClick, disabled}: ButtonProps) => (
    <Button
        emphasis='quaternary'
        size='small'
        compact={true}
        leadingIcon={<Icon glyph={<CloseCircleOutlineIcon/>}/>}
        onClick={onClick}
        disabled={disabled}
    >
        <FormattedMessage defaultMessage='Cancel run'/>
    </Button>
);
