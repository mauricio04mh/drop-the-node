# E1 · Caída de una fuente durante la reproducción

Experimento controlado de la Fase 1. Pone a prueba la garantía central del P10, seguir sonando cuando cae una fuente y queda otra válida, y observa qué hace Ray ante cada tipo de fallo en vez de suponerlo.

Las predicciones de este documento se escribieron **antes** de ejecutar el experimento.

## Escenario

Cinco almacenes (S = 5, N = 3) en una sola máquina, cada uno un actor de Ray en su propio proceso. Un cliente reproduce una pista sin altavoces (`HeadlessOutput` a velocidad real: el mismo reloj de 48 kHz que la tarjeta de sonido). Cuando la reproducción va por el segundo 12, se provoca un fallo en uno o varios almacenes.

| Caso | Fallo | Qué representa |
|---|---|---|
| F0 | Ninguno | Referencia |
| F1 | `kill -9` del almacén que más segmentos sirve, sin elegir el momento | Caída de proceso; Ray lo reinicia |
| F2 | `kill -9` del almacén preferido de un segmento, 50 ms de audio antes de que se pida | Caída de proceso que la reproducción sí llega a ver |
| F3 | Se quita para siempre el almacén que más segmentos sirve (`ray.kill(no_restart=True)`) | Caída sin vuelta |
| F4 | Se congela el almacén que más segmentos sirve (`SIGSTOP`) durante 12 s y luego se reanuda (`SIGCONT`) | Almacén colgado o aislado por la red, y curación |
| F5 | Se quitan para siempre dos almacenes a la vez | El máximo que se promete tolerar (F = 2) |
| F6 | Se quitan para siempre los tres almacenes que guardan un mismo segmento todavía no pedido | Más allá de lo prometido: el límite |

«El almacén que más segmentos sirve» es el primero del orden de colocación para más segmentos de los que faltan por pedir; así el fallo afecta al mayor número de lecturas.

## Carga

Una pista: un tono de 40 s, recodificado a Opus 128 kbit/s en 21 segmentos fMP4 (20 de 2 s y uno corto). Un solo cliente. Antes de cada repetición se arrancan almacenes nuevos y vacíos y se sube la pista, así que ninguna repetición hereda estado de otra.

## Afirmaciones bajo prueba

De `decisions.md`, «Qué hace el reproductor cuando una lectura falla»:

- **Corrección:** el audio entregado al decodificador es idéntico byte a byte a la versión guardada al subir, o la reproducción termina con un error. Nunca se salta un segmento.
- **Objetivo:** con como mucho 2 almacenes caídos, la reproducción no tiene cortes, siempre que el retraso de duplicación más el tiempo de lectura de otra réplica sea menor que el audio en el búfer.
- **Límite:** si ninguna réplica de un segmento responde durante `DTN_GIVE_UP_SECONDS`, la reproducción termina con `Unavailable`.

Y sobre Ray, la pregunta de la metodología: ¿qué semántica de fallo **observamos**, y no supusimos?

## Predicción

`decisions.md` predijo antes de programar el reproductor que «matar el almacén que está sirviendo una pista no produce ningún corte». Por caso:

| Caso | Resultado | Cortes | Cambios de fuente | Audio idéntico |
|---|---|---|---|---|
| F0 | `finished` | 0 | 0 | sí |
| F1 | `finished` | 0 | 0 en la mayoría de repeticiones: Ray reinicia el proceso en menos de 0,5 s y las lecturas posteriores no ven la caída. *No es una predicción a ciegas: se observó al probar #11.* | sí |
| F2 | `finished` | 0 | al menos 1 en el segmento elegido; cuesta del orden del retraso de duplicación (decenas de ms), no los 1,4–2 s que tarda Ray en dar el error | sí |
| F3 | `finished` | 0 | 1 por cada segmento restante cuyo preferido es el almacén quitado (motivo `error` el primero, `suspect` los demás) | sí |
| F4 | `finished` | 0 | mientras está congelado, como F3 (motivos `hedged` y `suspect`); tras reanudarlo, la sonda lo readmite en unos 2 s y vuelve a servir segmentos | sí |
| F5 | `finished` | 0 | como F3, con los dos almacenes | sí |
| F6 | `failed` con `Unavailable` (código 4) | 1, que empieza cuando se agota el búfer, unos 16 s de audio después de pedir el segmento perdido | — | no, pero termina con error y no se salta nada |

## Configuración

Todos los parámetros con su valor por defecto (`decisions.md`, «Parámetros»): `DTN_BUFFER_SECONDS=16`, `DTN_PREROLL_SECONDS=4`, `DTN_GIVE_UP_SECONDS=30`, `DTN_SEGMENT_SECONDS=2`, retraso de duplicación adaptativo, plazo de sospecha entre 200 y 2000 ms. Ray 2.58, Python y `ffmpeg` del entorno de pruebas (el script los registra). 5 repeticiones por caso.

Para repetirlo, desde `prototype/`:

```bash
python -m experiments.source_failure --repetitions 5 --out ../docs/experiments/E1-resultados
```

## Disparador del fallo

`prototype/experiments/source_failure.py` sigue la posición de reproducción con `PlaybackSession.status()` y dispara el fallo cuando llega al segundo 12 (en F2, cuando llega a 50 ms de audio antes de que se pida el segmento elegido). `kill -9` y `SIGSTOP`/`SIGCONT` se envían al PID del proceso del almacén; quitarlo para siempre es `ray.kill(no_restart=True)`.

## Evidencia recogida

En `E1-resultados/`, una línea JSON por repetición con:

- el resumen de la sesión (resultado, tiempo hasta sonar, cortes, cambios de fuente, segmentos por almacén) y si el audio entregado coincide con el guardado;
- todos los eventos de la sesión, con su tiempo;
- todas las lecturas (`get_traced`): segmento, almacén preferido, almacén que respondió, motivo y latencia;
- el momento del fallo y, en F1 y F2, el PID del almacén antes y después y cuánto tardó en volver a responder.

## Resultado observado

*Pendiente de ejecutar.*

## Conclusión

*Pendiente.*

## Incertidumbre restante

*Pendiente.*
