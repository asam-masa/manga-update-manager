import type {Page} from '@playwright/test';
import {test, expect} from './fixture';

function control(page: Page, patch: Record<string, unknown>) {
    return page.evaluate(patch => Object.assign((window as unknown as {__restoreTest: object}).__restoreTest, patch), patch);
}

function calls(page: Page) {
    return page.evaluate(() => (window as unknown as {__browserTestCalls: string[]}).__browserTestCalls);
}

async function open(page: Page) {
    await page.goto('/');
    await page.getByRole('button', {name: '復元', exact: true}).click();
    return page.getByRole('dialog', {name: '復元'});
}

test('選択取消・入力確認失敗・選び直しと確認中止', async ({page}, info) => {
    const dialog = await open(page);
    const heading = dialog.getByRole('heading', {name: '復元'});
    await expect(heading).toBeFocused();
    const select = dialog.getByRole('button', {name: 'ZIPを選択'});
    await control(page, {selection: 'cancel'});
    await select.click();
    await expect(select).toBeEnabled();
    await expect(dialog.getByRole('alert')).toHaveCount(0);
    await control(page, {selection: 'restore_selection_failed'});
    await select.click();
    await expect(dialog.getByRole('alert')).toContainText('バックアップを選択できませんでした');
    await control(page, {selection: 'ok'});
    await select.click();
    await expect(dialog.getByText('backup.zip')).toBeVisible();
    await expect(dialog.getByText('12件')).toBeVisible();
    await expect(dialog.getByText('2件', {exact: true})).toBeVisible();
    await expect(heading).toBeFocused();
    await page.keyboard.press('Enter');
    expect(await calls(page)).not.toContain('StartRestore');
    await page.screenshot({path: info.outputPath('restore-confirmation.png')});
    await control(page, {selection: 'cancel'});
    await dialog.getByRole('button', {name: '選び直す'}).click();
    await expect(select).toBeEnabled();
    await expect(dialog.getByRole('button', {name: '復元する'})).toHaveCount(0);
    await control(page, {selection: 'ok'});
    await select.click();
    await expect(dialog.getByText('backup.zip')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.getByRole('button', {name: '復元', exact: true})).toBeFocused();
    expect((await calls(page)).filter(name => name === 'CancelRestoreSelection')).toHaveLength(2);
    expect(await calls(page)).not.toContain('StartRestore');
});

for (const [outcome, message] of [
    ['completed', '復元が完了しました'],
    ['restart_required', 'データを保全するため処理を停止しました'],
    ['lost', '処理結果を確認できません'],
]) {
    test(`復元中と終了操作（${outcome}）`, async ({page}, info) => {
        const dialog = await open(page);
        await control(page, {hold: true, status: outcome});
        await dialog.getByRole('button', {name: 'ZIPを選択'}).click();
        await dialog.getByRole('button', {name: '復元する'}).click();
        await expect(dialog.getByRole('status')).toContainText('復元しています');
        await page.keyboard.press('Escape');
        await expect(dialog).toBeVisible();
        await expect(dialog.getByRole('button')).toHaveCount(0);
        await control(page, {hold: false});
        await expect(dialog.getByText(message, {exact: false})).toBeVisible();
        await page.keyboard.press('Escape');
        await expect(dialog).toBeVisible();
        await expect(dialog.getByRole('button')).toHaveCount(1);
        await page.screenshot({path: info.outputPath(`restore-${outcome}.png`)});
        await expect(dialog.getByRole('heading', {name: '復元'})).toBeFocused();
        await page.keyboard.press('Tab');
        await expect(dialog.getByRole('button', {name: 'アプリを終了'})).toBeFocused();
        await page.keyboard.press('Enter');
        await expect(dialog.getByText('アプリが終了しない場合', {exact: false})).toBeVisible();
        expect((await calls(page)).filter(name => name === 'StartRestore')).toHaveLength(1);
        expect(await calls(page)).toContain('Quit');
    });
}

for (const status of ['selection_changed', 'stopped', 'rejected']) {
    test(`安全に停止した場合は選択を破棄する（${status}）`, async ({page}) => {
        const dialog = await open(page);
        await control(page, {status});
        await dialog.getByRole('button', {name: 'ZIPを選択'}).click();
        await dialog.getByRole('button', {name: '復元する'}).click();
        await expect(dialog.getByRole('alert')).toContainText('選び直してください');
        await expect(dialog.getByRole('button', {name: '復元する'})).toHaveCount(0);
        await expect(dialog.getByRole('button', {name: 'ZIPを選択'})).toBeEnabled();
        if (status === 'rejected') expect(await calls(page)).toContain('CancelRestoreSelection');
    });
}

test('ZIP選択で解放を確認できない場合は復元を開始しない', async ({page}) => {
    const dialog = await open(page);
    await control(page, {selection: 'restore_restart_required'});
    await dialog.getByRole('button', {name: 'ZIPを選択'}).click();
    await expect(dialog.getByRole('alert')).toContainText('データを保全するため処理を停止しました');
    await expect(dialog.getByRole('button', {name: 'アプリを終了'})).toBeVisible();
    expect(await calls(page)).not.toContain('StartRestore');
});
