import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { createMockServices } from '@/services/mock';
import { renderRoutes } from '@/test/render';

import { ShareDialog, type ShareDialogProps } from './ShareDialog';

function renderDialog(
  props: Partial<ShareDialogProps> = {},
  services = createMockServices({ initialAccessKey: 'nexoadmin' }),
) {
  const onClose = vi.fn();
  const view = renderRoutes(
    [
      {
        path: '/',
        element: (
          <ShareDialog
            opened
            onClose={onClose}
            bucket="media"
            objectKey="docs/report.pdf"
            {...props}
          />
        ),
      },
    ],
    { services },
  );
  return { ...view, services, onClose };
}

// covers: D-SHR-01
describe('ShareDialog (TD-U-10)', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  it('creates a managed link valid at most 7 days with the 7 days preset', async () => {
    const user = userEvent.setup();
    const { services } = renderDialog();
    const create = vi.spyOn(services.shares, 'create');
    await user.click(await screen.findByRole('radio', { name: '7 days' }));
    await user.click(screen.getByRole('button', { name: 'Create link' }));
    await screen.findByText(/Share link created/);
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({
        bucket: 'media',
        key: 'docs/report.pdf',
        prefix: false,
        permission: 'download',
        expiresIn: 604_800,
      }),
    );
    expect(screen.getByRole('img', { name: 'QR code of the link' })).toBeInTheDocument();
  });

  it('shares a video as a stream: a player link and the HLS playlist', async () => {
    const user = userEvent.setup();
    const { services } = renderDialog({ objectKey: 'clips/intro.mp4' });
    const create = vi.spyOn(services.shares, 'create');
    const toggle = await screen.findByRole('switch', { name: /Stream as a video/ });
    expect(toggle).toBeChecked();
    // A stream is a download, signed by a managed share, served as is.
    expect(screen.queryByRole('textbox', { name: /When opened/ })).not.toBeInTheDocument();
    expect(screen.getByRole('switch', { name: /Raw presigned link/ })).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Create link' }));
    const player = await screen.findByRole('textbox', { name: 'Player link' });
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({ key: 'clips/intro.mp4', permission: 'download', stream: true }),
    );
    expect((player as HTMLInputElement).value).toMatch(
      /^http:\/\/localhost:9000\/nexo\/media\/player\/#\/nexo\/media\/v1\/media\/master\.m3u8\?key=clips%2Fintro\.mp4&/,
    );
    const playlist = screen.getByRole('textbox', { name: 'HLS playlist' });
    expect((playlist as HTMLInputElement).value).toMatch(
      /^http:\/\/localhost:9000\/nexo\/media\/v1\/media\/master\.m3u8\?/,
    );
  });

  it('shares the file of a video on request', async () => {
    const user = userEvent.setup();
    const { services } = renderDialog({ objectKey: 'clips/intro.mp4' });
    const create = vi.spyOn(services.shares, 'create');
    await user.click(await screen.findByRole('switch', { name: /Stream as a video/ }));
    await user.click(screen.getByRole('button', { name: 'Create link' }));
    await screen.findByRole('textbox', { name: 'Link' });
    expect(create).toHaveBeenCalledWith(expect.not.objectContaining({ stream: true }));
  });

  it('offers no stream for other objects', async () => {
    renderDialog();
    await screen.findByRole('button', { name: 'Create link' });
    expect(screen.queryByRole('switch', { name: /Stream as a video/ })).not.toBeInTheDocument();
  });

  it('shares an image covered by an image rule in the best format for the viewer', async () => {
    const user = userEvent.setup();
    const services = createMockServices({ initialAccessKey: 'nexoadmin' });
    await services.media.set('media', { rules: [{ id: 'images', images: {} }] });
    const create = vi.spyOn(services.shares, 'create');
    renderDialog({ objectKey: 'photos/2026/beach.png' }, services);
    const toggle = await screen.findByRole('switch', {
      name: /Image link \(best format for the viewer\)/,
    });
    expect(toggle).not.toBeChecked();
    await user.click(toggle);
    // The image route serves the image as it is: no disposition, no raw link.
    expect(screen.queryByRole('textbox', { name: /When opened/ })).not.toBeInTheDocument();
    expect(screen.getByRole('switch', { name: /Raw presigned link/ })).toBeDisabled();
    expect(screen.getByRole('radio', { name: 'Upload' })).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Create link' }));
    const link = await screen.findByRole('textbox', { name: 'Link' });
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({
        key: 'photos/2026/beach.png',
        permission: 'download',
        image: true,
      }),
    );
    expect((link as HTMLInputElement).value).toMatch(
      /^http:\/\/localhost:9000\/nexo\/media\/v1\/media\/image\/photos\/2026\/beach\.png\?/,
    );
  });

  it('falls back on the variants when the rules cannot be read', async () => {
    const services = createMockServices({ initialAccessKey: 'nexoadmin' });
    const { ApiError } = await import('@/services');
    vi.spyOn(services.media, 'get').mockRejectedValue(
      new ApiError({ title: 'Forbidden', status: 403, code: 'access_denied', detail: 'no' }),
    );
    vi.spyOn(services.media, 'status').mockResolvedValue({
      state: 'done',
      current: true,
      images: [
        {
          format: 'webp',
          width: 0,
          pixelWidth: 10,
          pixelHeight: 10,
          size: 100,
          contentType: 'image/webp',
          url: '/x',
        },
      ],
    });
    renderDialog({ objectKey: 'photos/2026/beach.png' }, services);
    expect(
      await screen.findByRole('switch', { name: /Image link \(best format for the viewer\)/ }),
    ).toBeInTheDocument();
  });

  it('offers no image link for an image no image rule covers', async () => {
    const services = createMockServices({ initialAccessKey: 'nexoadmin' });
    const get = vi.spyOn(services.media, 'get');
    await services.media.set('media', { rules: [{ id: 'v', poster: true }] });
    renderDialog({ objectKey: 'photos/2026/beach.png' }, services);
    await screen.findByRole('button', { name: 'Create link' });
    await waitFor(() => {
      expect(get).toHaveResolved();
    });
    expect(screen.queryByRole('switch', { name: /Image link/ })).not.toBeInTheDocument();
  });

  it('refuses a custom expiration beyond 7 days', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-10-08T12:00:00Z'));
    const user = userEvent.setup();
    renderDialog();
    await user.click(await screen.findByRole('radio', { name: 'Until…' }));
    // Without a date the link cannot be created.
    expect(screen.getByRole('button', { name: 'Create link' })).toBeDisabled();
    expect(screen.getByText('Pick the expiration date.')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: /Expiration date/ }));
    // Days within 7 days are selectable, later ones are not.
    expect(screen.getByRole('button', { name: '15 October 2026' })).toBeEnabled();
    expect(screen.getByRole('button', { name: '16 October 2026' })).toBeDisabled();
    expect(screen.getByRole('button', { name: '20 October 2026' })).toBeDisabled();
  });

  it('copies the link to the clipboard', async () => {
    const user = userEvent.setup();
    renderDialog();
    await user.click(await screen.findByRole('button', { name: 'Create link' }));
    const link = await screen.findByRole('textbox', { name: 'Link' });
    const url = (link as HTMLInputElement).value;
    expect(url).toMatch(/^http:\/\/localhost:9000\/media\/docs\/report\.pdf\?/);
    await user.click(screen.getByRole('button', { name: 'Copy link' }));
    await waitFor(async () => {
      expect(await navigator.clipboard.readText()).toBe(url);
    });
  });

  it('sends the content disposition of downloads', async () => {
    const user = userEvent.setup();
    const { services } = renderDialog();
    const create = vi.spyOn(services.shares, 'create');
    await user.click(await screen.findByRole('textbox', { name: /When opened/ }));
    await user.click(await screen.findByRole('option', { name: 'Download as a file' }));
    await user.click(screen.getByRole('button', { name: 'Create link' }));
    await screen.findByText(/Share link created/);
    expect(create).toHaveBeenCalledWith(
      expect.objectContaining({ contentDisposition: 'attachment; filename="report.pdf"' }),
    );
  });

  it('warns that a raw presigned link cannot be revoked and signs it with /presign', async () => {
    const user = userEvent.setup();
    const { services } = renderDialog({ versionId: 'v1' });
    const presign = vi.spyOn(services.shares, 'presign');
    const create = vi.spyOn(services.shares, 'create');
    await user.click(await screen.findByRole('radio', { name: 'Upload' }));
    await user.click(screen.getByRole('switch', { name: /Raw presigned link/ }));
    expect(screen.getByRole('alert')).toHaveTextContent(/cannot be revoked/);
    await user.click(screen.getByRole('button', { name: 'Create link' }));
    await screen.findByText(/It cannot be revoked/);
    expect(presign).toHaveBeenCalledWith(
      expect.objectContaining({
        method: 'PUT',
        bucket: 'media',
        key: 'docs/report.pdf',
        versionId: 'v1',
      }),
    );
    expect(create).not.toHaveBeenCalled();
    expect(screen.getByText(/--upload-file/)).toBeInTheDocument();
  });

  it('shares a prefix for download only', async () => {
    const user = userEvent.setup();
    const { services } = renderDialog({ objectKey: undefined, prefix: 'docs/' });
    const create = vi.spyOn(services.shares, 'create');
    expect(await screen.findByRole('radio', { name: 'Upload' })).toBeDisabled();
    expect(screen.getByRole('switch', { name: /Raw presigned link/ })).toBeDisabled();
    const form = screen.getByRole('form', { name: 'Share settings' });
    await user.click(within(form).getByRole('button', { name: 'Create link' }));
    await screen.findByText(/Share link created/);
    expect(create).toHaveBeenCalledWith(expect.objectContaining({ key: 'docs/', prefix: true }));
  });

  // Regression: a federated session (OpenID Connect, LDAP) has no IAM user
  // to own the service account of a managed link, so the server refuses
  // it; the dialog offers raw presigned links of objects only.
  describe('in a federated session', () => {
    async function federatedServices() {
      const services = createMockServices({
        initialAccessKey: 'nexoadmin',
        authProviders: { ldap: true },
        ldapAccounts: { carol: 'carol-pw' },
      });
      await services.session.loginLDAP('carol', 'carol-pw');
      return services;
    }

    it('signs a raw presigned link instead of a managed one', async () => {
      const user = userEvent.setup();
      const { services } = renderDialog(
        { objectKey: 'clips/intro.mp4' },
        await federatedServices(),
      );
      const presign = vi.spyOn(services.shares, 'presign');
      const create = vi.spyOn(services.shares, 'create');
      expect(await screen.findByRole('status')).toHaveTextContent(/raw presigned links only/);
      const raw = screen.getByRole('switch', { name: /Raw presigned link/ });
      expect(raw).toBeChecked();
      expect(raw).toBeDisabled();
      // A stream is served by a managed link only.
      expect(screen.queryByRole('switch', { name: /Stream as a video/ })).not.toBeInTheDocument();
      await user.click(screen.getByRole('button', { name: 'Create link' }));
      await waitFor(() => {
        expect(presign).toHaveBeenCalledWith(
          expect.objectContaining({ method: 'GET', bucket: 'media', key: 'clips/intro.mp4' }),
        );
      });
      expect(create).not.toHaveBeenCalled();
    });

    it('cannot share a folder', async () => {
      const { services } = renderDialog(
        { objectKey: undefined, prefix: 'docs/' },
        await federatedServices(),
      );
      const create = vi.spyOn(services.shares, 'create');
      expect(await screen.findByRole('status')).toHaveTextContent(/a folder can only be shared/);
      const form = screen.getByRole('form', { name: 'Share settings' });
      expect(within(form).getByRole('button', { name: 'Create link' })).toBeDisabled();
      expect(create).not.toHaveBeenCalled();
    });
  });

  // Regression (D-SHR-01): the dialog showed the ListObjectsV2 URL of the
  // prefix, an XML listing that downloads nothing; the objects are handed
  // out one link each, all revoked with the share.
  it('hands out one link per object of a shared prefix', async () => {
    const user = userEvent.setup();
    const { services } = renderDialog({ objectKey: undefined, prefix: 'photos/2026/' });
    const links = vi.spyOn(services.shares, 'links');
    const form = await screen.findByRole('form', { name: 'Share settings' });
    await user.click(within(form).getByRole('button', { name: 'Create link' }));
    const table = await screen.findByRole('table', { name: 'Links of the shared objects' });
    expect(links).toHaveBeenCalledWith(expect.stringMatching(/^mock/), { limit: 100 });
    expect(screen.getByText(/2 objects, one link each/)).toBeInTheDocument();
    const beach = within(table).getByRole('link', { name: 'photos/2026/beach.png' });
    expect(beach).toHaveAttribute(
      'href',
      expect.stringMatching(/^http:\/\/localhost:9000\/media\/photos\/2026\/beach\.png\?/),
    );
    expect(
      within(table).getByRole('link', { name: 'photos/2026/città di notte.png' }),
    ).toBeInTheDocument();
    // The listing URL of the prefix is not offered as the link.
    expect(screen.queryByRole('textbox', { name: 'Link' })).not.toBeInTheDocument();
    await user.click(
      within(table).getByRole('button', { name: 'Copy the link of photos/2026/beach.png' }),
    );
    await waitFor(async () => {
      expect(await navigator.clipboard.readText()).toBe(beach.getAttribute('href'));
    });
    await user.click(screen.getByRole('button', { name: 'Copy all links' }));
    await waitFor(async () => {
      expect((await navigator.clipboard.readText()).split('\n')).toHaveLength(2);
    });
  });
});
