# Pruebas de contrato comunes

Una sola batería que se ejecuta contra el prototipo (Python y Ray) y contra la versión nativa (Go) y comprueba que las dos cumplen [`docs/contract.md`](../../docs/contract.md). Solo ejecuta `dtn --json …` y mira lo que imprime y su código de salida (§ 6). No importa código de ninguna de las dos versiones: al terminar, la sesión falla si se cargó algún módulo `dtn`.

## Entorno

Las dos versiones tienen que usar **el mismo `ffmpeg`**, porque de él dependen los bytes de cada segmento y, por tanto, el identificador de cada pista (§ 2.4, Supuesto). En la versión nativa solo recodifica el cliente, que se ejecuta en la máquina y no en los contenedores, así que basta con ejecutar las dos en la misma máquina. `test_the_same_upload_gives_the_same_id_in_both_versions` lo comprueba con [`reference_ids.json`](reference_ids.json), que guarda, para cada versión de `ffmpeg`, el identificador que dieron las dos versiones para una subida fija. Con una versión de `ffmpeg` que no esté ahí, la prueba se salta: hay que añadir el identificador que den las dos.

El prototipo necesita Python 3.12 y las dependencias de `prototype/requirements.txt`. Con `uv`, en un entorno fuera del repositorio:

```bash
uv venv -p 3.12 ~/.venvs/dtn-contract && . ~/.venvs/dtn-contract/bin/activate
uv pip install -r prototype/requirements.txt    # Ray 2.58.0 y pytest 9.2.0
ffmpeg -version | head -1                       # la misma en las dos versiones
```

Ese entorno ejecuta la batería contra las dos versiones. La nativa necesita además el binario `dtn`.

## Ejecutarla

Contra el prototipo, con sus almacenes en marcha:

```bash
cd prototype && ray start --head && python -m dtn.admin start && cd ..
python -I -m pytest tests/contract --target prototype
```

Contra la versión nativa, con el clúster en marcha y el cliente compilado:

```bash
cd native && ./deploy/cluster.sh up && go build -o /tmp/dtn ./cmd/dtn && cd ..
python -I -m pytest tests/contract --target native --dtn /tmp/dtn
```

`--target` es obligatorio, para no ejecutarla nunca contra la versión equivocada. `--dtn` cambia la orden que ejecuta `dtn`: por defecto es `python -m dtn` desde `prototype/` en el prototipo, y `dtn` del `PATH` en la nativa. `-m "not faults"` deja fuera las pruebas que congelan almacenes, que son las más lentas.

## Cómo está hecha

- **Papeles.** En la nativa, cada orden usa el certificado del papel que le toca (`cluster.sh env PAPEL`): `uploader` para subir, `curator` para retirar y `listener` para lo demás. El prototipo no tiene papeles y no hace caso de esas variables.
- **Datos.** Cada prueba sube su propio audio, distinto de todos los demás, porque retirar una grabación retira también las pistas que se suban después con el mismo archivo (§ 3.4). Así la batería se puede repetir sobre los mismos almacenes sin vaciarlos.
- **Almacenes que no contestan.** Las pruebas de fallos congelan almacenes (SIGSTOP) con la herramienta de cada versión: `python -m dtn.admin freeze` o `native/deploy/cluster.sh freeze`. Congelar es lo único que tienen las dos con el mismo significado: un almacén vivo que no contesta, que el contrato cuenta como caído (§ 4).
- **Ningún almacén en marcha** (§ 6, código 4). El prototipo busca sus almacenes en un espacio de nombres de Ray vacío (`DTN_RAY_NAMESPACE`); la nativa, en direcciones donde no escucha nadie (`DTN_MEMBERS_FILE`).

## Diferencias esperadas

Son las que el contrato anota como «el prototipo no implementa». Las pruebas de la versión nativa llevan `@pytest.mark.native_only(motivo)` y contra el prototipo se saltan con el motivo en el resumen (`-rs`):

| Diferencia | Contrato | Pruebas |
|---|---|---|
| Permisos: papeles, el error `Forbidden` (código 6) y el certificado que falta (código 1) | § 2.1, § 2.7 | `test_only_a_curator_may_withdraw`, `test_only_an_uploader_may_upload`, `test_every_role_may_search_list_and_play`, `test_without_a_certificate_nothing_reaches_a_store` |
| Retirar solo una pista (`--only-track`) | § 3.4 | `test_only_track_*`, `test_the_recording_after_only_track_still_withdraws_it` |
| `search` y `list` sin ningún almacén en marcha: el prototipo termina con el código 4; la nativa responde una lista vacía con `complete = false` y el código 0 | § 6 | `test_the_native_search_with_no_stores_is_empty_and_incomplete` |

Las pruebas con `prototype_only` comprueban el otro lado: que el prototipo rechaza `--only-track` con el código 2 y que su búsqueda sin almacenes termina con el código 4. Si el prototipo cambia, fallan y avisan de que esta tabla se ha quedado vieja.

## Qué no prueba esta batería y dónde se prueba

| Promesa | Por qué no está aquí | Dónde se prueba |
|---|---|---|
| Caídas de nodos enteros y particiones de red (§ 4) | El prototipo tiene todos sus almacenes en una sola máquina: es la tercera diferencia que anota el contrato. | Nativa: `native/tests/dtn_test.go` y `network_test.go`, con nodos reales |
| Un segmento perdido termina la reproducción con `NotFound` (código 3) | Provocarlo exige borrar el segmento dentro de los almacenes, y su identificador solo está en el manifiesto, que es interno. | Prototipo: `test_lost_segment_fails_at_once`, `test_play_of_a_lost_segment_fails_with_its_code`. Nativa: `TestALostSegmentFailsAtOnce` |
| Una copia dañada nunca llega a quien usa el sistema | Igual: hay que dañar una copia concreta dentro de un almacén. | Prototipo: `test_damaged_copy_is_skipped_and_audio_stays_correct` y las de `test_store.py`. Nativa: `TestTheTraceSaysWhyTheSourceChanged`, `TestADamagedCopyIsNotSpread` y las de `store_test.go` |
| El audio entregado es idéntico byte a byte al subido | `dtn play --headless` no saca el audio, solo los eventos. | Las pruebas de reproducción de cada versión |
| Lo que el contrato formula con «puede» (por ejemplo, que suene una pista retirada si al empezar no contestan N almacenes) | El contrato permite que pase y que no pase: no hay nada que exigir. Lo obligatorio, el aviso `withdrawal_checked = false`, sí se prueba aquí. | — |
| Los objetivos: sin cortes con 2 almacenes caídos, la reparación copia las lápidas a todos | Son medidas que dependen de la máquina y de la carga, no un resultado que se apruebe o se suspenda. | Experimentos E1–E5 (`docs/experiments/`) |
| Pausar y continuar, y el panel web | `dtn` no tiene orden para pausar, y el panel solo existe en el prototipo. | Prototipo: `test_pause_freezes_the_position_and_resume_continues`, `test_paused_time_is_not_stall_time` y `test_panel.py`. Nativa: `TestPausedTimeIsNeitherPlayedNorStalled` |

## Detalles que la batería tolera

El contrato no fija estos detalles, y las dos versiones no siempre coinciden en ellos:

- El prototipo escribe el JSON con espacios después de `:` y `,`; la nativa, sin espacios. La batería lee JSON, no compara texto.
- En el resumen de una reproducción terminada, el prototipo pone `"error": null, "message": null` y la nativa no incluye esas claves.
- Los textos de uso y de los errores de configuración no son iguales. La batería mira la clase de error y el código.
- Lo que imprime `withdraw` con `--json` (`{"withdrawn": ID}` en las dos) no lo fija el contrato: la batería solo exige un objeto.
- `NotFound` dice si la pista está retirada o no existe solo en el mensaje («was withdrawn: MOTIVO» o «no store has …»), igual en las dos. La batería lo mira ahí.

## Hallazgos

La batería encontró dos cosas que se corrigen en el PR de `fix/contract-findings`. Mientras tanto, las pruebas afectadas llevan `@pytest.mark.known_defect(motivo)` y salen como fallos esperados (`xfail`):

- **Código de salida del prototipo.** Con almacenes congelados, Ray puede cambiar a 1 el código de salida de `dtn` cuando la orden termina con llamadas pendientes. Una subida que imprimió su `track_id` terminó con 1 en 4 de 6 intentos, y un `play` que terminó con `failed` salió con 1 en lugar de 4. Afecta a las pruebas de `test_faults.py` contra el prototipo. Como es intermitente, la marca no es estricta y algunas pasan igual.
- **El `op_id` de los errores anteriores a la operación.** El contrato dice que todo error lleva su identificador de operación (§ 2.1), pero las dos versiones lo dan como `null` cuando la operación no llegó a empezar: un error de configuración, ningún almacén en marcha y, en la nativa, `Forbidden`. Lo comprueba `test_errors_before_the_operation_carry_an_op_id`, que falla en las dos. Lo correcto es el código, así que se corrige el texto del contrato.
