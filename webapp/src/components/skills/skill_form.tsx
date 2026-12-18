// Copyright (c) 2023-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

import React, {useState, useRef, useCallback} from 'react';
import styled from 'styled-components';
import {FormattedMessage, useIntl} from 'react-intl';

import {Button} from '@mattermost/compass-ui/components/button';
import {ErrorMessage} from '@mattermost/compass-ui/components/error-message';
import {Radio} from '@mattermost/compass-ui/components/radio';
import {TextArea} from '@mattermost/compass-ui/components/text-area';
import {TextInput} from '@mattermost/compass-ui/components/text-input';

import {useMenuTransition} from '@/hooks/use_menu_transition';
import {useIsLicensedFor} from '@/license';

import {Skill} from '@/types';
import {MaxSkillDescriptionRunes} from '@/types/agents';
import Dropdown from '../dropdown';

import ContextVariablesDropdown from './context_variables_dropdown';

const FormLayout = styled.div<{$stickyFooter?: boolean}>`
    display: flex;
    flex-direction: column;
    background-color: var(--center-channel-bg);

    ${({$stickyFooter}) =>
        $stickyFooter &&
        `
        flex: 1;
        min-height: 0;
    `}
`;

const FormBody = styled.div<{$stickyFooter?: boolean; $flush?: boolean}>`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxl);
    padding: ${({$flush}) => ($flush ? 'var(--spacing-xl) 0 0' : 'var(--spacing-xl) var(--spacing-xxxl) 0')};

    ${({$stickyFooter}) =>
        $stickyFooter && `
        flex: 1;
        min-height: 0;
        overflow-y: auto;
    `}
`;

const FormFooter = styled.div<{$flush?: boolean}>`
    display: flex;
    justify-content: flex-end;
    align-items: center;
    gap: var(--spacing-xs);
    flex-shrink: 0;
    padding: ${({$flush}) => ($flush ? 'var(--spacing-l) 0 var(--spacing-xxl)' : 'var(--spacing-l) var(--spacing-xxxl) var(--spacing-xxl)')};
    border-top: 1px solid rgba(var(--center-channel-color-rgb), 0.08);
`;

/** Read-only and legacy single-block layout */
const FormContainer = styled.div<{$flush?: boolean}>`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxl);
    padding: ${({$flush}) => ($flush ? 'var(--spacing-xl) 0' : 'var(--spacing-xl) var(--spacing-xxxl)')};
    background-color: var(--center-channel-bg);
`;

const FieldGroup = styled.div`
    display: flex;
    flex-direction: column;
    gap: var(--spacing-xxxs);
    position: relative;
`;

const RadioGroup = styled.div`
    display: flex;
    align-items: center;
    gap: var(--spacing-xl);
`;

const InlineRadio = styled(Radio)`
    && {
        width: auto;
    }
`;

const PrivateNote = styled.span`
    margin-left: var(--spacing-xxs);
    color: rgba(var(--center-channel-color-rgb), 0.56);
    font-size: var(--font-size-75);
`;

const VisibilityLabel = styled.div`
    font-size: var(--font-size-75);
    font-weight: var(--font-weight-regular);
    line-height: var(--line-height-75);
    color: rgba(var(--center-channel-color-rgb), 0.64);
    margin-bottom: var(--spacing-xxxs);
`;

const InstructionsHeader = styled.div`
    display: flex;
    align-items: center;
    justify-content: space-between;
`;

const InstructionsLabel = styled.label`
    font-size: var(--font-size-75);
    font-weight: var(--font-weight-regular);
    line-height: var(--line-height-75);
    color: rgba(var(--center-channel-color-rgb), 0.64);
`;

const DeleteButton = styled(Button)`
    margin-right: auto;
`;

const ReadOnlyText = styled.div`
    font-size: var(--font-size-100);
    line-height: var(--line-height-100);
    color: var(--center-channel-color);
    padding: var(--spacing-xxxs) 0;
    white-space: pre-wrap;
`;

const ReadOnlyMuted = styled(ReadOnlyText)`
    color: rgba(var(--center-channel-color-rgb), 0.56);
`;

interface SkillFormProps {
    skill?: Skill;
    onSave: (data: {name: string; description: string; template: string; is_shared: boolean}) => void | Promise<void>;
    onDiscard: () => void;
    onDelete?: () => void;
    readOnly?: boolean;

    /** When true, actions sit in a footer bar and the body scrolls (new skill modal). */
    stickyFooter?: boolean;

    /** Drop the horizontal inset when the host column already provides it (page layout). */
    flush?: boolean;
}

const SkillForm = ({skill, onSave, onDiscard, onDelete, readOnly, stickyFooter, flush}: SkillFormProps) => {
    const intl = useIntl();
    const [name, setName] = useState(skill?.name ?? '');
    const [description, setDescription] = useState(skill?.description ?? '');
    const [template, setTemplate] = useState(skill?.template ?? '');
    const [isShared, setIsShared] = useState(skill?.is_shared ?? false);
    const sharedSkillsLicensed = useIsLicensedFor('shared_skills');
    const canShare = sharedSkillsLicensed || isShared;
    const [showContextVars, setShowContextVars] = useState(false);
    const contextVarsMenu = useMenuTransition(showContextVars);
    const [errors, setErrors] = useState<{name?: boolean; template?: boolean}>({});
    const [isSaving, setIsSaving] = useState(false);
    const templateRef = useRef<HTMLTextAreaElement>(null);

    const handleSave = useCallback(async () => {
        if (isSaving) {
            return;
        }
        const newErrors: {name?: boolean; template?: boolean} = {};
        if (!name.trim()) {
            newErrors.name = true;
        }
        if (!template.trim()) {
            newErrors.template = true;
        }
        if (newErrors.name || newErrors.template) {
            setErrors(newErrors);
            return;
        }
        setErrors({});
        setIsSaving(true);
        try {
            await onSave({name: name.trim(), description: description.trim(), template: template.trim(), is_shared: isShared});
        } finally {
            setIsSaving(false);
        }
    }, [name, description, template, isShared, onSave, isSaving]);

    const handleInsertVariable = useCallback((variable: string) => {
        const textarea = templateRef.current;
        if (textarea) {
            const start = textarea.selectionStart;
            const end = textarea.selectionEnd;
            const newValue = template.substring(0, start) + variable + template.substring(end);
            setTemplate(newValue);

            // Set cursor position after inserted variable
            requestAnimationFrame(() => {
                textarea.focus();
                const newPos = start + variable.length;
                textarea.setSelectionRange(newPos, newPos);
            });
        } else {
            setTemplate(template + variable);
        }
        setShowContextVars(false);
    }, [template]);

    if (readOnly) {
        return (
            <FormContainer $flush={flush}>
                <FieldGroup>
                    <VisibilityLabel>
                        <FormattedMessage defaultMessage='Visibility'/>
                    </VisibilityLabel>
                    <ReadOnlyText>
                        {skill?.is_shared ? (
                            <FormattedMessage defaultMessage='Public'/>
                        ) : (
                            <FormattedMessage defaultMessage='Private'/>
                        )}
                    </ReadOnlyText>
                </FieldGroup>
                <FieldGroup>
                    <VisibilityLabel>
                        <FormattedMessage defaultMessage='Action Title'/>
                    </VisibilityLabel>
                    <ReadOnlyText>{skill?.name}</ReadOnlyText>
                </FieldGroup>
                {skill?.description && (
                    <FieldGroup>
                        <VisibilityLabel>
                            <FormattedMessage defaultMessage='Brief Description'/>
                        </VisibilityLabel>
                        <ReadOnlyMuted>{skill.description}</ReadOnlyMuted>
                    </FieldGroup>
                )}
                <FieldGroup>
                    <VisibilityLabel>
                        <FormattedMessage defaultMessage='Instructions'/>
                    </VisibilityLabel>
                    <ReadOnlyText>{skill?.template}</ReadOnlyText>
                </FieldGroup>
            </FormContainer>
        );
    }

    const actions = (
        <>
            {onDelete && (
                <DeleteButton
                    emphasis='tertiary'
                    destructive={true}
                    onClick={onDelete}
                    disabled={isSaving}
                >
                    <FormattedMessage defaultMessage='Delete'/>
                </DeleteButton>
            )}
            <Button
                emphasis='tertiary'
                onClick={onDiscard}
                disabled={isSaving}
            >
                <FormattedMessage defaultMessage='Discard'/>
            </Button>
            <Button
                emphasis='primary'
                onClick={handleSave}
                loading={isSaving}
            >
                <FormattedMessage defaultMessage='Save'/>
            </Button>
        </>
    );

    return (
        <FormLayout $stickyFooter={stickyFooter}>
            <FormBody
                $stickyFooter={stickyFooter}
                $flush={flush}
            >
                <FieldGroup>
                    <VisibilityLabel>
                        <FormattedMessage defaultMessage='Visibility'/>
                    </VisibilityLabel>
                    <RadioGroup>
                        {canShare && (
                            <InlineRadio
                                name={`visibility-${skill?.id ?? 'new'}`}
                                checked={isShared}
                                disabled={!sharedSkillsLicensed}
                                onChange={() => setIsShared(true)}
                            >
                                <FormattedMessage defaultMessage='Public'/>
                            </InlineRadio>
                        )}
                        <InlineRadio
                            name={`visibility-${skill?.id ?? 'new'}`}
                            checked={!isShared}
                            onChange={() => setIsShared(false)}
                        >
                            <FormattedMessage defaultMessage='Private'/>
                            <PrivateNote>
                                <FormattedMessage defaultMessage='(only you)'/>
                            </PrivateNote>
                        </InlineRadio>
                    </RadioGroup>
                </FieldGroup>
                <FieldGroup>
                    <TextInput
                        id={`skill-name-${skill?.id ?? 'new'}`}
                        label={<FormattedMessage defaultMessage='Action Title'/>}
                        value={name}
                        maxLength={64}
                        invalid={errors.name}
                        onChange={(e) => {
                            setName(e.target.value);
                            if (errors.name) {
                                setErrors((prev) => ({...prev, name: false}));
                            }
                        }}
                        placeholder={intl.formatMessage({defaultMessage: 'Enter a title for your skill'})}
                    />
                    {errors.name && (
                        <ErrorMessage message={<FormattedMessage defaultMessage='Action title is required'/>}/>
                    )}
                </FieldGroup>
                <FieldGroup>
                    <TextArea
                        id={`skill-description-${skill?.id ?? 'new'}`}
                        label={<FormattedMessage defaultMessage='Brief Description'/>}
                        rows={2}
                        maxLength={MaxSkillDescriptionRunes}
                        value={description}
                        onChange={(e) => setDescription(e.target.value)}
                        placeholder={intl.formatMessage({defaultMessage: 'Enter a brief description'})}
                    />
                </FieldGroup>
                <FieldGroup>
                    <InstructionsHeader>
                        <InstructionsLabel htmlFor={`skill-template-${skill?.id ?? 'new'}`}>
                            <FormattedMessage defaultMessage='Instructions'/>
                        </InstructionsLabel>
                        <Dropdown
                            target={
                                <Button
                                    emphasis='quaternary'
                                    size='x-small'
                                    onClick={() => setShowContextVars(!showContextVars)}
                                    aria-label={intl.formatMessage({defaultMessage: 'Insert context variable'})}
                                >
                                    <FormattedMessage defaultMessage='Context Variables'/>
                                </Button>
                            }
                            isOpen={contextVarsMenu.rendered}
                            onOpenChange={setShowContextVars}
                            placement='bottom-end'
                        >
                            <ContextVariablesDropdown
                                onSelect={handleInsertVariable}
                                open={showContextVars}
                                onExited={contextVarsMenu.onExited}
                            />
                        </Dropdown>
                    </InstructionsHeader>
                    <TextArea
                        id={`skill-template-${skill?.id ?? 'new'}`}
                        ref={templateRef}
                        rows={6}
                        value={template}
                        invalid={errors.template}
                        onChange={(e) => {
                            setTemplate(e.target.value);
                            if (errors.template) {
                                setErrors((prev) => ({...prev, template: false}));
                            }
                        }}
                        placeholder={intl.formatMessage({defaultMessage: 'Enter the skill instructions'})}
                    />
                    {errors.template && (
                        <ErrorMessage message={<FormattedMessage defaultMessage='Instructions are required'/>}/>
                    )}
                </FieldGroup>
            </FormBody>
            <FormFooter $flush={flush}>{actions}</FormFooter>
        </FormLayout>
    );
};

export default SkillForm;
