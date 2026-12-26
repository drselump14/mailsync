defmodule MailsyncImap.Go do
  @moduledoc """
  Asks the mailsync binary for accounts and credentials, so that config parsing,
  OAuth and the keychain live only in Go.
  """

  alias MailsyncImap.Account

  @timeout :timer.seconds(90)

  @type credential :: %{auth: :password | :xoauth2, user: String.t(), secret: String.t()}

  @spec accounts(Path.t()) ::
          {:ok, %{socket: Path.t(), imapd_socket: Path.t(), accounts: [Account.t()]}}
          | {:error, term}
  def accounts(bin) do
    with {:ok, reply} <- run(bin, ["accounts"]) do
      %{"socket" => socket, "imapd_socket" => imapd_socket, "accounts" => accounts} = reply
      accounts = Enum.map(accounts, &Account.from_json/1)
      {:ok, %{socket: socket, imapd_socket: imapd_socket, accounts: accounts}}
    end
  end

  @doc """
  The credential of an account. `{:error, {:needs_auth, text}}` means that the user
  has to sign in again. `renew?` forces a new access token.
  """
  @spec credential(Path.t(), String.t(), boolean) ::
          {:ok, credential} | {:error, {:needs_auth, String.t()} | term}
  def credential(bin, account, renew?) do
    args = if renew?, do: ["credential", account, "--renew"], else: ["credential", account]

    with {:ok, reply} <- run(bin, args), do: parse_credential(reply)
  end

  defp parse_credential(%{"error" => text, "needs_auth" => true}),
    do: {:error, {:needs_auth, text}}

  defp parse_credential(%{"error" => text}), do: {:error, {:credential, text}}

  defp parse_credential(%{"auth" => auth, "user" => user, "secret" => secret}),
    do: {:ok, %{auth: auth(auth), user: user, secret: secret}}

  defp auth("password"), do: :password
  defp auth("xoauth2"), do: :xoauth2

  # In a task, because System.cmd/3 has no timeout and a keychain prompt can hang.
  # Output is never part of an error: it may hold a secret.
  defp run(bin, args) do
    task = Task.async(fn -> command(bin, ["imapd" | args]) end)

    case Task.yield(task, @timeout) || Task.shutdown(task, :brutal_kill) do
      {:ok, {output, 0}} -> decode(output)
      {:ok, {_output, status}} when is_integer(status) -> {:error, {:mailsync_exit, status}}
      {:ok, {:error, reason}} -> {:error, {:mailsync_not_run, reason}}
      {:exit, _reason} -> {:error, :mailsync_failed}
      nil -> {:error, :mailsync_timeout}
    end
  end

  # A missing binary raises, for example while a new build replaces it.
  defp command(bin, args) do
    System.cmd(bin, args)
  rescue
    error in ErlangError -> {:error, error.original}
  end

  defp decode(output) do
    with {:error, _reason} <- JSON.decode(output), do: {:error, :mailsync_bad_output}
  end
end
