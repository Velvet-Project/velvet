import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';
import { configService } from '../../../config/runtime';
import ActivateTV from '../ActivateTV';

const config = {
  ...configService.getConfigSync(),
  VITE_DISABLE_AUTH: 'false',
  VITE_OIDC_AUTHORITY: 'https://id.example/tenant',
  VELVET_DEVICE_VERIFICATION_URI: 'https://id.example/activate?tenant=one',
};

describe('TV activation', () => {
  it('leaves code entry with the provider unless explicitly enabled', () => {
    render(<ActivateTV config={config} />);
    expect(screen.getByRole('link')).toHaveAttribute('href', config.VELVET_DEVICE_VERIFICATION_URI);
    expect(screen.queryByRole('textbox')).toBeNull();
    expect(screen.getByText(/^Only approve a request you started/)).toBeInTheDocument();
  });

  it('only sends the typed code to the configured provider after a click', () => {
    const assign = vi.fn();
    const location = window.location;
    vi.stubGlobal('location', {
      ...location,
      search: '?code=OTHER&next=https://other.example',
      assign,
    });
    try {
      render(<ActivateTV config={{ ...config, VELVET_DEVICE_CODE_PARAMETER: 'user_code' }} />);
      const field = screen.getByRole('textbox');
      expect(field).toHaveValue('');
      expect(screen.getByRole('button')).toBeDisabled();
      fireEvent.change(field, { target: { value: ' A-b&3 ' } });
      expect(assign).not.toHaveBeenCalled();
      fireEvent.click(screen.getByRole('button'));
      expect(assign).toHaveBeenCalledWith(
        'https://id.example/activate?tenant=one&user_code=A-b%263'
      );
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it.each([
    '',
    'http://id.example/device',
    'https://other.example',
    'https://user@id.example/',
    'invalid',
  ])('keeps QR fallback for %s', (url) => {
    render(<ActivateTV config={{ ...config, VELVET_DEVICE_VERIFICATION_URI: url }} />);
    expect(screen.getByText(/QR code/)).toBeInTheDocument();
    expect(screen.getByText(/^Only approve a request you started/)).toBeInTheDocument();
    expect(screen.queryByRole('link')).toBeNull();
  });
});
