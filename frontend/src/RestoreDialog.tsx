import {useLayoutEffect, useRef, useState} from 'react';
import {CancelRestoreSelection, SelectRestoreArchive, StartRestore} from '../wailsjs/go/main/App';
import {Quit} from '../wailsjs/runtime/runtime';
import type {main} from '../wailsjs/go/models';
import {apiErrorCode, registrationDate} from './work-display';

type RestoreState =
    | {phase: 'choose'; message?: string}
    | {phase: 'confirm'; selection: main.RestoreSelectionDTO}
    | {phase: 'selecting' | 'cancelling' | 'running'}
    | {phase: 'completed' | 'restart' | 'unknown'};

const failures: Record<string, string> = {
    selection_changed: '選択したZIPが変わりました。選び直してください。',
    stopped: '復元を途中で停止しました。ZIPを確認して選び直してください。',
    rejected: '復元を開始できませんでした。他の操作が終わってからZIPを選び直してください。',
};

export function RestoreDialog({onClose}: {onClose: () => void}) {
    const [state, setState] = useState<RestoreState>({phase: 'choose'});
    const [quitRequested, setQuitRequested] = useState(false);
    const pending = useRef(false);
    const dialog = useRef<HTMLDialogElement>(null);
    const heading = useRef<HTMLHeadingElement>(null);
    const {phase} = state;

    useLayoutEffect(() => {
        const node = dialog.current!;
        node.showModal();
        return () => node.close();
    }, []);
    useLayoutEffect(() => {
        heading.current?.focus();
    }, [phase]);

    async function select() {
        if (pending.current || (state.phase !== 'choose' && state.phase !== 'confirm')) return;
        pending.current = true;
        setState({phase: 'selecting'});
        try {
            if (state.phase === 'confirm') await CancelRestoreSelection(state.selection.id);
            const selection = await SelectRestoreArchive();
            if (selection.cancelled) {
                setState({phase: 'choose'});
            } else if (selection.id && selection.fileName &&
                !Number.isNaN(Date.parse(selection.createdAt)) &&
                Number.isSafeInteger(selection.included) && selection.included >= 0 &&
                Number.isSafeInteger(selection.omitted) && selection.omitted >= 0) {
                setState({phase: 'confirm', selection});
            } else {
                setState({phase: 'unknown'});
            }
        } catch (error) {
            const code = apiErrorCode(error);
            if (code === 'restore_selection_failed') {
                setState({phase: 'choose', message: 'バックアップを選択できませんでした。他の操作やZIPを確認し、選び直してください。'});
            } else {
                setState({phase: code === 'restore_restart_required' ? 'restart' : 'unknown'});
            }
        } finally {
            pending.current = false;
        }
    }

    async function close() {
        if (pending.current) return;
        if (state.phase === 'choose') {
            onClose();
        } else if (state.phase === 'confirm') {
            pending.current = true;
            setState({phase: 'cancelling'});
            try {
                await CancelRestoreSelection(state.selection.id);
                onClose();
            } catch {
                setState({phase: 'unknown'});
            } finally {
                pending.current = false;
            }
        }
    }

    async function start() {
        if (pending.current || state.phase !== 'confirm') return;
        pending.current = true;
        setState({phase: 'running'});
        try {
            const {status} = await StartRestore(state.selection.id);
            switch (status) {
            case 'completed':
                setState({phase: 'completed'});
                break;
            case 'restart_required':
                setState({phase: 'restart'});
                break;
            case 'rejected':
                // The App can reject a busy request before consuming the ID.
                await CancelRestoreSelection(state.selection.id);
                setState({phase: 'choose', message: failures.rejected});
                break;
            case 'selection_changed':
            case 'stopped':
                setState({phase: 'choose', message: failures[status]});
                break;
            default:
                setState({phase: 'unknown'});
            }
        } catch {
            setState({phase: 'unknown'});
        } finally {
            pending.current = false;
        }
    }

    const terminal = phase === 'completed' || phase === 'restart' || phase === 'unknown';
    return <dialog ref={dialog} className="edit-dialog" aria-labelledby="restore-dialog-title"
        onCancel={(event) => {event.preventDefault(); void close();}}>
        <h2 id="restore-dialog-title" ref={heading} tabIndex={-1}>復元</h2>
        {state.phase === 'choose' && <>
            <p>バックアップZIPから、現在のデータを一式置き換えます。</p>
            {state.message && <p role="alert">{state.message}</p>}
        </>}
        {state.phase === 'confirm' && <>
            <dl className="restore-selection">
                <dt>ファイル名</dt><dd>{state.selection.fileName}</dd>
                <dt>バックアップ日時（日本時間）</dt><dd>{registrationDate(state.selection.createdAt)}</dd>
                <dt>含まれる画像</dt><dd>{state.selection.included}件</dd>
                <dt>除外された画像</dt><dd>{state.selection.omitted}件</dd>
            </dl>
            <p>現在のデータを一式置き換えます。バックアップ以降の変更は引き継がれません。</p>
        </>}
        {phase === 'selecting' && <p role="status">ZIPを選択・確認しています。</p>}
        {phase === 'cancelling' && <p role="status">選択を取り消しています。</p>}
        {phase === 'running' && <p role="status">復元しています。処理が終わるまでお待ちください。</p>}
        {phase === 'completed' && <p role="status">復元が完了しました。アプリを終了し、再起動してください。</p>}
        {phase === 'restart' && <p role="alert">データを保全するため処理を停止しました。アプリを終了し、再起動後に状態を確認してください。</p>}
        {phase === 'unknown' && <p role="alert">処理結果を確認できません。アプリを終了し、再起動後に状態を確認してください。</p>}
        {terminal && quitRequested && <p role="status">アプリが終了しない場合は、処理が終わるまで待ってからもう一度お試しください。</p>}
        <footer className="edit-footer restore-actions">
            {(phase === 'choose' || phase === 'confirm') &&
                <button type="button" className="secondary-button" onClick={() => void close()}>閉じる</button>}
            {phase === 'confirm' && <>
                <button type="button" className="secondary-button" onClick={() => void select()}>選び直す</button>
                <button type="button" className="primary-button" onClick={() => void start()}>復元する</button>
            </>}
            {phase === 'choose' && <button type="button" className="primary-button" onClick={() => void select()}>ZIPを選択</button>}
            {terminal && <button type="button" className="primary-button" onClick={() => {
                setQuitRequested(true);
                Quit();
            }}>アプリを終了</button>}
        </footer>
    </dialog>;
}
