export const LOGOUT_PATH = '/auth/logout';

// Sign-out is a POST so other sites cannot end the session with a link or an image. A real form
// submission (not fetch) keeps it a navigation, so the gateway can redirect the browser on to
// the identity provider's logout page.
export const submitLogout = (): void => {
  const form = document.createElement('form');
  form.method = 'POST';
  form.action = LOGOUT_PATH;
  form.hidden = true;
  document.body.appendChild(form);
  form.submit();
};

export const reloadPage = (): void => window.location.reload();
